// Package p2p tries to open a direct, NAT-traversing connection between the
// two peers using WebRTC data channels (ICE + STUN + DTLS + SCTP, via pion).
//
// Signaling (exchanging offer/answer) happens over the relay connection, and
// the SDP is encrypted with the PAKE-derived key. The SDP contains the DTLS
// certificate fingerprint, so a malicious relay can't swap in its own and
// man-in-the-middle the direct path.
package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/webrtc/v4"
)

// DefaultSTUN are public STUN servers used to learn our public IP:port.
var DefaultSTUN = []string{"stun:stun.l.google.com:19302", "stun:stun.cloudflare.com:3478"}

type Config struct {
	STUN []string
	// NoCandidates disables all local network interfaces. Only used to
	// simulate "direct connection impossible" in tests and demos.
	NoCandidates bool
	// GatherTimeout bounds how long we wait for ICE candidate gathering.
	GatherTimeout time.Duration
}

type Peer struct {
	pc     *webrtc.PeerConnection
	dc     *webrtc.DataChannel
	opened chan datachannel.ReadWriteCloser
	failed chan struct{}
	closed chan struct{}
	once   sync.Once
	cOnce  sync.Once
	cfg    Config
}

func New(cfg Config) (*Peer, error) {
	if cfg.GatherTimeout == 0 {
		cfg.GatherTimeout = 5 * time.Second
	}
	var se webrtc.SettingEngine
	se.DetachDataChannels() // use the channel as a plain ReadWriteCloser
	if cfg.NoCandidates {
		se.SetIPFilter(func(net.IP) bool { return false })
	}
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))

	var ice []webrtc.ICEServer
	if len(cfg.STUN) > 0 {
		ice = []webrtc.ICEServer{{URLs: cfg.STUN}}
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: ice})
	if err != nil {
		return nil, err
	}
	p := &Peer{pc: pc, opened: make(chan datachannel.ReadWriteCloser, 1), failed: make(chan struct{}), closed: make(chan struct{}), cfg: cfg}

	// A pre-negotiated channel (same ID on both sides) skips an extra
	// round-trip and is symmetric: both peers just wait for it to open.
	negotiated, id := true, uint16(0)
	ordered := true
	dc, err := pc.CreateDataChannel("qshare", &webrtc.DataChannelInit{Negotiated: &negotiated, ID: &id, Ordered: &ordered})
	if err != nil {
		pc.Close()
		return nil, err
	}
	p.dc = dc
	dc.OnOpen(func() {
		raw, err := dc.Detach()
		if err != nil {
			p.fail()
			return
		}
		p.opened <- raw
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateFailed {
			p.fail()
		}
	})
	return p, nil
}

func (p *Peer) fail() { p.once.Do(func() { close(p.failed) }) }

// gather waits for ICE gathering (bounded) and returns our full SDP as JSON.
func (p *Peer) gather(ctx context.Context) ([]byte, error) {
	done := webrtc.GatheringCompletePromise(p.pc)
	select {
	case <-done:
	case <-time.After(p.cfg.GatherTimeout):
		// Use whatever candidates we have; slow STUN servers shouldn't block us.
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return json.Marshal(p.pc.LocalDescription())
}

// Offer creates the sender's offer.
func (p *Peer) Offer(ctx context.Context) ([]byte, error) {
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	if err := p.pc.SetLocalDescription(offer); err != nil {
		return nil, err
	}
	return p.gather(ctx)
}

// Answer applies the sender's offer and returns the receiver's answer.
func (p *Peer) Answer(ctx context.Context, offerJSON []byte) ([]byte, error) {
	var offer webrtc.SessionDescription
	if err := json.Unmarshal(offerJSON, &offer); err != nil {
		return nil, fmt.Errorf("bad offer: %w", err)
	}
	if err := p.pc.SetRemoteDescription(offer); err != nil {
		return nil, err
	}
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return nil, err
	}
	if err := p.pc.SetLocalDescription(answer); err != nil {
		return nil, err
	}
	return p.gather(ctx)
}

// SetAnswer applies the receiver's answer on the sender side.
func (p *Peer) SetAnswer(answerJSON []byte) error {
	var answer webrtc.SessionDescription
	if err := json.Unmarshal(answerJSON, &answer); err != nil {
		return fmt.Errorf("bad answer: %w", err)
	}
	return p.pc.SetRemoteDescription(answer)
}

// ErrNoDirect means ICE couldn't find a working path in time.
var ErrNoDirect = errors.New("direct connection not possible")

// Wait blocks until the data channel is open, ICE fails, or the timeout hits.
func (p *Peer) Wait(ctx context.Context, timeout time.Duration) (*Stream, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case raw := <-p.opened:
		return newStream(raw, p.dc, p.closed), nil
	case <-p.failed:
		return nil, ErrNoDirect
	case <-t.C:
		return nil, ErrNoDirect
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Route describes the selected ICE candidate pair, e.g. "host 192.168.1.5 <-> host 192.168.1.9".
func (p *Peer) Route() string {
	sctp := p.pc.SCTP()
	if sctp == nil {
		return ""
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		return ""
	}
	return fmt.Sprintf("%s %s <-> %s %s", pair.Local.Typ, pair.Local.Address, pair.Remote.Typ, pair.Remote.Address)
}

func (p *Peer) Close() error {
	p.cOnce.Do(func() { close(p.closed) })
	return p.pc.Close()
}

// Stream adapts a message-oriented data channel into a byte stream.
// Stream is the direct connection as a byte stream.
type Stream struct {
	raw    datachannel.ReadWriteCloser
	dc     *webrtc.DataChannel
	rbuf   []byte
	rest   []byte
	low    chan struct{}
	closed chan struct{}
}

const (
	maxMessage    = 16 * 1024   // conservative SCTP message size
	highWaterMark = 1024 * 1024 // pause writing above this much unsent data
	lowWaterMark  = 256 * 1024
)

func newStream(raw datachannel.ReadWriteCloser, dc *webrtc.DataChannel, closed chan struct{}) *Stream {
	s := &Stream{raw: raw, dc: dc, rbuf: make([]byte, 64*1024), low: make(chan struct{}, 1), closed: closed}
	dc.SetBufferedAmountLowThreshold(lowWaterMark)
	dc.OnBufferedAmountLow(func() {
		select {
		case s.low <- struct{}{}:
		default:
		}
	})
	return s
}

func (s *Stream) Read(p []byte) (int, error) {
	if len(s.rest) == 0 {
		n, err := s.raw.Read(s.rbuf)
		if n == 0 {
			return 0, err
		}
		s.rest = s.rbuf[:n]
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

// Write splits data into messages and applies backpressure, otherwise a fast
// disk would queue the whole file in memory faster than the network drains it.
func (s *Stream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		for s.dc.BufferedAmount() > highWaterMark {
			select {
			case <-s.low:
			case <-s.closed:
				return written, io.ErrClosedPipe
			case <-time.After(50 * time.Millisecond):
			}
		}
		m := min(len(p), maxMessage)
		n, err := s.raw.Write(p[:m])
		written += n
		if err != nil {
			return written, err
		}
		p = p[m:]
	}
	return written, nil
}

// Flush waits until everything written has left our send buffer.
func (s *Stream) Flush(timeout time.Duration) {
	if s == nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for s.dc.BufferedAmount() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *Stream) Close() error { return s.raw.Close() }

// Candidates summarizes the ICE candidate types in our and the peer's SDP,
// e.g. "you: host×2 srflx×1; peer: host×1 srflx×1". Used to explain why a
// direct connection didn't open: no srflx means STUN failed (UDP blocked);
// srflx on both sides that still fails usually means symmetric NAT.
func (p *Peer) Candidates() string {
	count := func(sd *webrtc.SessionDescription) string {
		if sd == nil {
			return "none"
		}
		n := map[string]int{}
		for _, line := range strings.Split(sd.SDP, "\n") {
			if i := strings.Index(line, " typ "); strings.HasPrefix(line, "a=candidate:") && i >= 0 {
				if f := strings.Fields(line[i+5:]); len(f) > 0 {
					n[f[0]]++
				}
			}
		}
		if len(n) == 0 {
			return "none"
		}
		var parts []string
		for _, typ := range []string{"host", "srflx", "prflx", "relay"} {
			if n[typ] > 0 {
				parts = append(parts, fmt.Sprintf("%s×%d", typ, n[typ]))
			}
		}
		return strings.Join(parts, " ")
	}
	return "you: " + count(p.pc.LocalDescription()) + "; peer: " + count(p.pc.RemoteDescription())
}
