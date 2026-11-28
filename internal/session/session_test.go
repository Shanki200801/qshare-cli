package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Shanki200801/qshare-cli/internal/relayserver"
)

func relay(t *testing.T) string {
	cfg := relayserver.DefaultConfig()
	cfg.JoinsPerMin = 0 // tests connect a lot
	ts := httptest.NewServer(relayserver.New(cfg).Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

type pair struct {
	sendRes, recvRes *Result
	sendErr, recvErr error
}

// transfer runs Send and Receive concurrently. recvCode can override the code.
func transfer(t *testing.T, send, recv Options, src, out string, mangle func(string) string) pair {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	codes := make(chan string, 1)
	var p pair
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		p.sendRes, p.sendErr = Send(ctx, send, src, func(c string) { codes <- c })
		if p.sendErr != nil {
			close(codes)
		}
	}()
	go func() {
		defer wg.Done()
		code, ok := <-codes
		if !ok {
			p.recvErr = errors.New("sender failed before code")
			return
		}
		if mangle != nil {
			code = mangle(code)
		}
		p.recvRes, p.recvErr = Receive(ctx, recv, code, out, nil)
	}()
	wg.Wait()
	return p
}

func randomFile(t *testing.T, size int) string {
	data := make([]byte, size)
	rand.Read(data)
	p := filepath.Join(t.TempDir(), "in.bin")
	os.WriteFile(p, data, 0o644)
	return p
}

func sameFile(t *testing.T, a, b string) {
	t.Helper()
	x, _ := os.ReadFile(a)
	y, err := os.ReadFile(b)
	if err != nil || !bytes.Equal(x, y) {
		t.Fatalf("files differ (%d vs %d bytes): %v", len(x), len(y), err)
	}
}

func TestRelayPathSizes(t *testing.T) {
	url := relay(t)
	o := Options{Relay: url, RelayOnly: true}
	for _, size := range []int{0, 1, 64 * 1024, 64*1024 + 1, 3_000_000} {
		src := randomFile(t, size)
		out := filepath.Join(t.TempDir(), "out.bin")
		p := transfer(t, o, o, src, out, nil)
		if p.sendErr != nil || p.recvErr != nil {
			t.Fatalf("size %d: send=%v recv=%v", size, p.sendErr, p.recvErr)
		}
		if p.recvRes.Path != "relay" || p.sendRes.SHA256 != p.recvRes.SHA256 {
			t.Fatalf("size %d: %+v %+v", size, p.sendRes, p.recvRes)
		}
		sameFile(t, src, out)
	}
}

func TestDirectPath(t *testing.T) {
	url := relay(t)
	o := Options{Relay: url} // no STUN: host candidates are enough on one machine
	src := randomFile(t, 5_000_000)
	out := filepath.Join(t.TempDir(), "out.bin")
	p := transfer(t, o, o, src, out, nil)
	if p.sendErr != nil || p.recvErr != nil {
		t.Fatalf("send=%v recv=%v", p.sendErr, p.recvErr)
	}
	if p.sendRes.Path != "direct" || p.recvRes.Path != "direct" {
		t.Fatalf("expected direct path, got sender=%s receiver=%s", p.sendRes.Path, p.recvRes.Path)
	}
	t.Logf("route: %s", p.sendRes.Route)
	sameFile(t, src, out)
}

func TestFallbackToRelay(t *testing.T) {
	url := relay(t)
	o := Options{Relay: url, NoCandidates: true, DirectTimeout: 2 * time.Second}
	src := randomFile(t, 200_000)
	out := filepath.Join(t.TempDir(), "out.bin")
	start := time.Now()
	p := transfer(t, o, o, src, out, nil)
	if p.sendErr != nil || p.recvErr != nil {
		t.Fatalf("send=%v recv=%v", p.sendErr, p.recvErr)
	}
	if p.sendRes.Path != "relay" || p.recvRes.Path != "relay" {
		t.Fatalf("expected relay fallback, got %s/%s", p.sendRes.Path, p.recvRes.Path)
	}
	t.Logf("fallback transfer took %v", time.Since(start))
	sameFile(t, src, out)
}

func TestWrongCode(t *testing.T) {
	url := relay(t)
	o := Options{Relay: url, RelayOnly: true}
	src := randomFile(t, 1000)
	out := filepath.Join(t.TempDir(), "out.bin")
	p := transfer(t, o, o, src, out, func(c string) string {
		parts := strings.Split(c, "-")
		parts[3] = "zzz"
		return strings.Join(parts, "-")
	})
	if !errors.Is(p.recvErr, ErrWrongCode) || !errors.Is(p.sendErr, ErrWrongCode) {
		t.Fatalf("want ErrWrongCode on both sides, got send=%v recv=%v", p.sendErr, p.recvErr)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("output must not be created on wrong code")
	}
}

func TestEkeyMismatch(t *testing.T) {
	url := relay(t)
	src := randomFile(t, 1000)
	out := filepath.Join(t.TempDir(), "out.bin")
	p := transfer(t, Options{Relay: url, RelayOnly: true, Ekey: "a"}, Options{Relay: url, RelayOnly: true, Ekey: "b"}, src, out, nil)
	if !errors.Is(p.recvErr, ErrWrongCode) {
		t.Fatalf("want ErrWrongCode, got %v", p.recvErr)
	}
}

func TestDirectory(t *testing.T) {
	url := relay(t)
	src := filepath.Join(t.TempDir(), "photos")
	os.MkdirAll(filepath.Join(src, "2024", "trip"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("A"), 0o644)
	os.WriteFile(filepath.Join(src, "2024", "trip", "b.bin"), bytes.Repeat([]byte{7}, 200_000), 0o644)
	out := filepath.Join(t.TempDir(), "photos-copy")
	o := Options{Relay: url}
	p := transfer(t, o, o, src, out, nil)
	if p.sendErr != nil || p.recvErr != nil {
		t.Fatalf("send=%v recv=%v", p.sendErr, p.recvErr)
	}
	sameFile(t, filepath.Join(src, "a.txt"), filepath.Join(out, "a.txt"))
	sameFile(t, filepath.Join(src, "2024", "trip", "b.bin"), filepath.Join(out, "2024", "trip", "b.bin"))
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"a.txt": "a.txt", "../../etc/passwd": "passwd", `..\..\x.exe`: "x.exe", "/abs/y": "y", "C:evil.txt": "C_evil.txt", "a\nb": "a_b"} {
		if got, err := safeName(in); err != nil || got != want {
			t.Errorf("safeName(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "..", "/", "."} {
		if _, err := safeName(bad); err == nil {
			t.Errorf("safeName(%q) should fail", bad)
		}
	}
}
