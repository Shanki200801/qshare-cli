package relayserver

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Shanki200801/qshare-cli/internal/relayclient"
)

func newRelay(t *testing.T, mut func(*Config)) string {
	cfg := DefaultConfig()
	cfg.Logger = nil
	if mut != nil {
		mut(&cfg)
	}
	ts := httptest.NewServer(New(cfg).Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestPairAndForward(t *testing.T) {
	url := newRelay(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s, status, err := relayclient.Dial(ctx, url, "42", "send", nil)
	if err != nil || status != "WAIT" {
		t.Fatalf("sender: %v %q", err, status)
	}
	if _, _, err := relayclient.Dial(ctx, url, "42", "send", nil); err != relayclient.ErrRoomInUse {
		t.Fatalf("second sender: want ErrRoomInUse, got %v", err)
	}
	r, status, err := relayclient.Dial(ctx, url, "42", "recv", nil)
	if err != nil || status != "PAIRED" {
		t.Fatalf("receiver: %v %q", err, status)
	}
	if err := s.WaitPaired(ctx); err != nil {
		t.Fatal(err)
	}

	// Sender writes right after pairing; nothing may be lost.
	payload := strings.Repeat("x", 300_000)
	go func() { io.WriteString(s, payload); s.Write([]byte("!")) }()
	buf := make([]byte, len(payload)+1)
	if _, err := io.ReadFull(r, buf); err != nil || string(buf) != payload+"!" {
		t.Fatalf("forwarding broken: %v", err)
	}
	// And back.
	r.Write([]byte("ack"))
	back := make([]byte, 3)
	if _, err := io.ReadFull(s, back); err != nil || string(back) != "ack" {
		t.Fatalf("reverse: %q %v", back, err)
	}
	s.Close()
	r.Close()

	// Room is one-time.
	if _, _, err := relayclient.Dial(ctx, url, "42", "recv", nil); err == nil || !strings.Contains(err.Error(), "no sender") {
		t.Fatalf("reuse: want no sender, got %v", err)
	}
}

func TestSenderLeavingFreesRoom(t *testing.T) {
	url := newRelay(t, nil)
	ctx := context.Background()
	s, _, err := relayclient.Dial(ctx, url, "7", "send", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s2, _, err := relayclient.Dial(ctx, url, "7", "send", nil)
		if err == nil {
			s2.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("room never freed: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRateLimit(t *testing.T) {
	url := newRelay(t, func(c *Config) { c.JoinsPerMin = 3; c.MissesPerMin = 100 })
	ctx := context.Background()
	var lastErr error
	for i := 0; i < 5; i++ {
		_, _, lastErr = relayclient.Dial(ctx, url, "9", "recv", nil)
	}
	if lastErr == nil || !strings.Contains(lastErr.Error(), "429") {
		t.Fatalf("want 429, got %v", lastErr)
	}
}

func TestRelayByteCap(t *testing.T) {
	url := newRelay(t, func(c *Config) { c.MaxRelayBytes = 1000 })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, _, _ := relayclient.Dial(ctx, url, "5", "send", nil)
	r, _, _ := relayclient.Dial(ctx, url, "5", "recv", nil)
	s.WaitPaired(ctx)
	go s.Write(make([]byte, 5000))
	n, _ := io.Copy(io.Discard, r)
	if n >= 5000 {
		t.Fatalf("cap not enforced: forwarded %d bytes", n)
	}
}

func TestClientIPIgnoresSpoofedXFF(t *testing.T) {
	s := New(Config{ProxyHops: 1})
	r := httptest.NewRequest("GET", "/ws", nil)
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.7") // client lied "1.2.3.4"; proxy appended the real IP
	if got := s.clientIP(r); got != "203.0.113.7" {
		t.Fatalf("got %s", got)
	}
	s = New(Config{ProxyHops: 2})
	if got := s.clientIP(r); got != "1.2.3.4" {
		t.Fatalf("hops=2: got %s", got)
	}
	s = New(Config{})
	if got := s.clientIP(r); got != "10.0.0.1" {
		t.Fatalf("no proxy: got %s", got)
	}
}
