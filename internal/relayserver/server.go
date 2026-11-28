// Package relayserver pairs a sender and a receiver that share a nameplate and
// then blindly forwards bytes between them over WebSockets.
//
// The relay never sees plaintext: everything after pairing is either a PAKE
// message (designed to be public) or AES-GCM ciphertext.
//
// Protocol (over a binary WebSocket, used as a byte stream):
//
//	GET /ws?room=<nameplate>&role=send|recv
//	relay -> sender:   "WAIT\n"   (room reserved, show the code to the user)
//	relay -> both:     "PAIRED\n" (start talking; bytes are now forwarded)
//	relay -> client:   "ERR <reason>\n" on failure
package relayserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

type Config struct {
	MaxRooms      int           // concurrent waiting senders
	WaitTimeout   time.Duration // how long a sender may wait for a receiver
	MaxRelayBytes int64         // per-transfer cap on relayed bytes, 0 = unlimited
	JoinsPerMin   int           // per-IP connection attempts per minute
	MissesPerMin  int           // per-IP lookups of unknown rooms per minute
	PingInterval  time.Duration
	// ProxyHops is how many reverse proxies we trust in front of the relay.
	// The client IP is the entry that many places from the RIGHT of
	// X-Forwarded-For: those are appended by our proxies. Entries further left
	// are whatever the client sent, so trusting them would let anyone spoof
	// their IP and dodge rate limits. 0 = ignore the header.
	ProxyHops int
	Logger    *slog.Logger
}

func DefaultConfig() Config {
	return Config{
		MaxRooms:      500,
		WaitTimeout:   15 * time.Minute,
		MaxRelayBytes: 2 << 30, // 2 GiB; direct P2P transfers don't count
		JoinsPerMin:   60,
		MissesPerMin:  10,
		PingInterval:  20 * time.Second,
		Logger:        slog.Default(),
	}
}

type Server struct {
	cfg    Config
	mu     sync.Mutex
	rooms  map[string]*peer
	joins  *limiter
	misses *limiter
	active atomic.Int64
}

type peer struct {
	nc      net.Conn
	r       *io.PipeReader // everything the client sends, read by a background goroutine
	gone    chan struct{}  // closed when the client's connection drops
	paired  chan struct{}  // closed when a receiver joins
	bridged chan struct{}  // closed when forwarding is over
}

func New(cfg Config) *Server {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Server{
		cfg:    cfg,
		rooms:  make(map[string]*peer),
		joins:  newLimiter(cfg.JoinsPerMin, time.Minute),
		misses: newLimiter(cfg.MissesPerMin, time.Minute),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "qshare relay: OK. Get the CLI at https://github.com/Shanki200801/qshare-cli")
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		waiting := len(s.rooms)
		s.mu.Unlock()
		fmt.Fprintf(w, "ok waiting=%d active=%d\n", waiting, s.active.Load())
	})
	mux.HandleFunc("/ws", s.handleWS)
	return mux
}

// StartJanitor periodically forgets old rate-limit entries.
func (s *Server) StartJanitor(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.joins.prune()
				s.misses.prune()
			}
		}
	}()
}

var roomRe = regexp.MustCompile(`^[0-9]{1,6}$`)

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.ProxyHops > 0 {
		var hops []string
		for _, h := range r.Header.Values("X-Forwarded-For") {
			for _, part := range strings.Split(h, ",") {
				if p := strings.TrimSpace(part); p != "" {
					hops = append(hops, p)
				}
			}
		}
		if i := len(hops) - s.cfg.ProxyHops; i >= 0 && i < len(hops) {
			return hops[i]
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	room, role := r.URL.Query().Get("room"), r.URL.Query().Get("role")
	if !roomRe.MatchString(room) || (role != "send" && role != "recv") {
		http.Error(w, "bad room or role", http.StatusBadRequest)
		return
	}
	ip := s.clientIP(r)
	if !s.joins.allow(ip) {
		http.Error(w, "rate limited, try again in a minute", http.StatusTooManyRequests)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	p := newPeer(ctx, c)
	defer p.nc.Close()
	go keepAlive(ctx, c, s.cfg.PingInterval)

	log := s.cfg.Logger.With("room", room, "role", role, "ip", ip)
	if os.Getenv("DEBUG_XFF") == "1" {
		log = log.With("xff", r.Header.Values("X-Forwarded-For"), "remote", r.RemoteAddr)
	}
	if role == "send" {
		s.handleSender(ctx, log, room, p)
	} else {
		s.handleReceiver(log, ip, room, p)
	}
}

func newPeer(ctx context.Context, c *websocket.Conn) *peer {
	nc := websocket.NetConn(ctx, c, websocket.MessageBinary)
	pr, pw := io.Pipe()
	p := &peer{nc: nc, r: pr, gone: make(chan struct{}), paired: make(chan struct{}), bridged: make(chan struct{})}
	// Always have a reader running: it notices disconnects while a sender is
	// waiting, and lets the websocket library answer pings. Data is handed over
	// through a pipe, so nothing is lost or buffered beyond one write.
	go func() {
		_, err := io.Copy(pw, nc)
		pw.CloseWithError(err)
		close(p.gone)
	}()
	return p
}

func keepAlive(ctx context.Context, c *websocket.Conn, every time.Duration) {
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, every)
			c.Ping(pctx) // keeps PaaS proxies from closing idle sockets
			cancel()
		}
	}
}

func (s *Server) handleSender(ctx context.Context, log *slog.Logger, room string, p *peer) {
	s.mu.Lock()
	if _, taken := s.rooms[room]; taken {
		s.mu.Unlock()
		io.WriteString(p.nc, "ERR room in use\n")
		return
	}
	if len(s.rooms) >= s.cfg.MaxRooms {
		s.mu.Unlock()
		io.WriteString(p.nc, "ERR relay busy, try again later\n")
		return
	}
	s.rooms[room] = p
	s.mu.Unlock()

	release := func() {
		s.mu.Lock()
		if s.rooms[room] == p {
			delete(s.rooms, room)
		}
		s.mu.Unlock()
	}
	if _, err := io.WriteString(p.nc, "WAIT\n"); err != nil {
		release()
		return
	}
	log.Info("sender waiting")
	timer := time.NewTimer(s.cfg.WaitTimeout)
	defer timer.Stop()
	select {
	case <-p.paired:
		// The receiver's handler runs the bridge; stay alive until it's done so
		// this connection's context isn't cancelled.
		<-p.bridged
	case <-p.gone:
		release()
		log.Info("sender left before pairing")
	case <-timer.C:
		release()
		io.WriteString(p.nc, "ERR timed out waiting for receiver\n")
		log.Info("sender timed out")
	case <-ctx.Done():
		release()
	}
}

func (s *Server) handleReceiver(log *slog.Logger, ip, room string, p *peer) {
	s.mu.Lock()
	sender, ok := s.rooms[room]
	if ok {
		delete(s.rooms, room) // one-time: a room pairs exactly once
	}
	s.mu.Unlock()
	if !ok {
		// Slow down anyone scanning room numbers.
		if !s.misses.allow(ip) {
			io.WriteString(p.nc, "ERR too many unknown codes, slow down\n")
		} else {
			io.WriteString(p.nc, "ERR no sender is waiting for that code (check it, or ask them to run send again)\n")
		}
		return
	}
	close(sender.paired)
	defer close(sender.bridged)

	// Tell both sides. Each line is written before any forwarded byte, so
	// they can't interleave with peer data.
	if _, err := io.WriteString(sender.nc, "PAIRED\n"); err != nil {
		return
	}
	if _, err := io.WriteString(p.nc, "PAIRED\n"); err != nil {
		sender.nc.Close()
		return
	}
	log.Info("paired")
	s.active.Add(1)
	defer s.active.Add(-1)
	start := time.Now()
	n, err := bridge(sender, p, s.cfg.MaxRelayBytes)
	log.Info("bridge closed", "bytes", n, "dur", time.Since(start).Round(time.Millisecond), "err", err)
}

var errCap = errors.New("relay byte cap reached")

// bridge forwards both directions until either side hangs up.
func bridge(a, b *peer, maxBytes int64) (int64, error) {
	var total atomic.Int64
	errc := make(chan error, 2)
	pump := func(dst, src *peer) {
		buf := make([]byte, 32*1024)
		for {
			n, err := src.r.Read(buf)
			if n > 0 {
				if maxBytes > 0 && total.Add(int64(n)) > maxBytes {
					errc <- errCap
					return
				}
				if _, werr := dst.nc.Write(buf[:n]); werr != nil {
					errc <- werr
					return
				}
			}
			if err != nil {
				errc <- err
				return
			}
		}
	}
	go pump(a, b)
	go pump(b, a)
	err := <-errc
	// One side finished or failed: close both so the other pump unblocks.
	a.nc.Close()
	b.nc.Close()
	<-errc
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return total.Load(), err
}

// limiter is a fixed-window counter per key.
type limiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newLimiter(limit int, w time.Duration) *limiter {
	return &limiter{limit: limit, window: w, hits: make(map[string]*window)}
}

func (l *limiter) allow(key string) bool {
	if l.limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	w, ok := l.hits[key]
	if !ok || now.Sub(w.start) >= l.window {
		l.hits[key] = &window{start: now, n: 1}
		return true
	}
	if w.n >= l.limit {
		return false
	}
	w.n++
	return true
}

func (l *limiter) prune() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for k, w := range l.hits {
		if now.Sub(w.start) >= l.window {
			delete(l.hits, k)
		}
	}
}
