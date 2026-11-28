// Package relayclient connects to the qshare relay over WebSocket and exposes
// the connection as a plain byte stream (io.ReadWriteCloser).
package relayclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Shanki200801/qshare-cli/internal/wire"
	"github.com/coder/websocket"
)

// ErrRoomInUse means another sender holds this nameplate; pick a new code.
var ErrRoomInUse = errors.New("room in use")

// Conn is a paired (or waiting) relay connection.
type Conn struct {
	nc net.Conn
	r  *io.PipeReader
}

func (c *Conn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *Conn) Write(p []byte) (int, error) { return c.nc.Write(p) }
func (c *Conn) Close() error                { c.r.Close(); return c.nc.Close() }

// URL turns a user-supplied relay address into a WebSocket URL.
//
//	"wss://relay.example.com/ws" -> unchanged
//	"https://relay.example.com"  -> "wss://relay.example.com/ws"
//	"localhost:8080"             -> "ws://localhost:8080/ws"
func URL(addr string) (string, error) {
	if !strings.Contains(addr, "://") {
		addr = "ws://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported relay scheme %q", u.Scheme)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/ws"
	}
	return u.String(), nil
}

// Dial connects with retries (a free-tier relay may need a few seconds to wake
// up) and returns once the relay accepted the room: "WAIT" for senders,
// "PAIRED" for receivers. notify, if set, is told about slow starts.
func Dial(ctx context.Context, addr, room, role string, notify func(string)) (*Conn, string, error) {
	base, err := URL(addr)
	if err != nil {
		return nil, "", err
	}
	full := fmt.Sprintf("%s?room=%s&role=%s", base, url.QueryEscape(room), role)

	deadline := time.Now().Add(90 * time.Second)
	backoff := time.Second
	warned := false
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		ws, resp, err := websocket.Dial(attemptCtx, full, nil)
		cancel()
		if err == nil {
			return handshake(ctx, ws)
		}
		if resp != nil && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusBadRequest) {
			return nil, "", fmt.Errorf("relay refused connection: %s", resp.Status)
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, "", fmt.Errorf("could not reach relay %s: %w", base, err)
		}
		if !warned && notify != nil {
			notify("Relay not answering yet (it may be waking up from sleep), retrying...")
			warned = true
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff *= 2
		}
	}
}

func handshake(ctx context.Context, ws *websocket.Conn) (*Conn, string, error) {
	ws.SetReadLimit(1 << 20)
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	pr, pw := io.Pipe()
	// A dedicated reader keeps the websocket answering the relay's pings even
	// while we're busy elsewhere (e.g. streaming over the direct P2P path).
	go func() {
		_, err := io.Copy(pw, nc)
		pw.CloseWithError(err)
	}()
	c := &Conn{nc: nc, r: pr}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	line, err := wire.ReadLine(c)
	if err != nil {
		c.Close()
		return nil, "", fmt.Errorf("relay closed the connection: %w", err)
	}
	return checkStatus(c, line)
}

func checkStatus(c *Conn, line string) (*Conn, string, error) {
	switch {
	case line == "WAIT" || line == "PAIRED":
		return c, line, nil
	case line == "ERR room in use":
		c.Close()
		return nil, "", ErrRoomInUse
	case strings.HasPrefix(line, "ERR "):
		c.Close()
		return nil, "", errors.New(strings.TrimPrefix(line, "ERR "))
	default:
		c.Close()
		return nil, "", fmt.Errorf("unexpected relay reply %q", line)
	}
}

// WaitPaired blocks (sender side) until the relay says a receiver joined.
func (c *Conn) WaitPaired(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	line, err := wire.ReadLine(c)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("relay connection lost while waiting: %w", err)
	}
	_, status, err := checkStatus(c, line)
	if err != nil {
		return err
	}
	if status != "PAIRED" {
		return fmt.Errorf("unexpected relay reply %q", status)
	}
	return nil
}
