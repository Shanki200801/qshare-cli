// Package session runs a complete qshare transfer on either side:
//
//  1. Rendezvous: both peers join the same relay room (the code's nameplate).
//  2. PAKE: they turn the shared code into a strong session key. Only someone
//     who knows the code derives the same key; the relay learns nothing.
//  3. Key confirmation: the sender sends encrypted file metadata. If the
//     receiver can't decrypt it, the code was wrong and both sides stop.
//  4. Path selection: they try a direct WebRTC connection (signaled through
//     the relay, encrypted). If it opens in time, data goes peer-to-peer;
//     otherwise it keeps flowing through the relay.
//  5. Transfer: the file is streamed in authenticated encrypted chunks and
//     verified end-to-end with SHA-256 before the receiver keeps it.
package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/schollz/pake/v3"

	"github.com/Shanki200801/qshare-cli/internal/archive"
	"github.com/Shanki200801/qshare-cli/internal/codegen"
	"github.com/Shanki200801/qshare-cli/internal/crypto"
	"github.com/Shanki200801/qshare-cli/internal/p2p"
	"github.com/Shanki200801/qshare-cli/internal/relayclient"
	"github.com/Shanki200801/qshare-cli/internal/wire"
)

type Options struct {
	Relay         string        // relay address, e.g. wss://host/ws
	Ekey          string        // optional extra secret mixed into the keys
	RelayOnly     bool          // skip the direct P2P attempt
	DirectTimeout time.Duration // how long to wait for the direct path
	STUN          []string      // STUN servers for NAT discovery
	NoCandidates  bool          // test hook: make direct connection impossible

	// Log receives human-readable status lines. May be nil.
	Log func(string)
	// Progress returns a writer that tracks bytes (e.g. a progress bar). May be nil.
	Progress func(total int64, label string) io.Writer
}

func (o *Options) log(format string, a ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(format, a...))
	}
}

func (o *Options) progress(total int64, label string) io.Writer {
	if o.Progress == nil {
		return io.Discard
	}
	return o.Progress(total, label)
}

func (o *Options) p2pConfig() p2p.Config {
	return p2p.Config{STUN: o.STUN, NoCandidates: o.NoCandidates}
}

// Meta describes what is being sent.
type Meta struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	IsDir bool   `json:"is_dir"` // payload is a zip of a directory
}

// Result summarizes a finished transfer.
type Result struct {
	Path    string // "direct" or "relay"
	Route   string // ICE candidate pair, when direct
	Bytes   int64
	SHA256  string
	SavedAs string // receiver only
}

var (
	ErrWrongCode = errors.New("wrong code or --ekey: the two sides derived different keys")
	ErrRejected  = errors.New("the receiver declined the transfer")
)

const (
	pathDirect = "direct"
	pathRelay  = "relay"
)

// ---------------------------------------------------------------- sender ---

// Send transfers src (a file or directory). onCode is called with the code to
// share as soon as the relay has reserved the room.
func Send(ctx context.Context, opts Options, src string, onCode func(code string)) (*Result, error) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	meta := Meta{Name: filepath.Base(abs)}
	payload := abs
	if info.IsDir() {
		opts.log("Zipping directory %s...", meta.Name)
		zipPath, err := archive.ZipDir(abs)
		if err != nil {
			return nil, fmt.Errorf("zip directory: %w", err)
		}
		defer os.Remove(zipPath)
		payload, meta.IsDir = zipPath, true
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file or directory", src)
	}
	f, err := os.Open(payload)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	meta.Size = st.Size()

	conn, code, err := reserveRoom(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	onCode(code)
	if err := conn.WaitPaired(ctx); err != nil {
		return nil, err
	}
	opts.log("Receiver connected. Verifying code...")

	keys, err := runPake(conn, code, opts.Ekey, 0)
	if err != nil {
		return nil, err
	}
	metaJSON, _ := json.Marshal(meta)
	if err := sendSealed(conn, keys, wire.MsgMeta, metaJSON); err != nil {
		return nil, err
	}
	ack, err := readSealed(conn, keys, wire.MsgAck)
	if err != nil {
		var pe *wire.PeerError
		if errors.As(err, &pe) && pe.Msg == "wrong code" || errors.Is(err, crypto.ErrAuth) {
			return nil, fmt.Errorf("%w (someone tried code %s with the wrong words; it is now used up, run send again)", ErrWrongCode, code)
		}
		return nil, err
	}
	if string(ack) != "accept" {
		return nil, ErrRejected
	}

	// Path selection.
	var peer *p2p.Peer
	var offer []byte
	if !opts.RelayOnly {
		peer, offer, err = makeOffer(ctx, opts)
		if err != nil {
			opts.log("Direct connection unavailable (%v); using relay.", err)
			peer, offer = nil, nil
		}
	}
	if peer != nil {
		defer peer.Close()
	}
	if err := sendSealed(conn, keys, wire.MsgOffer, offer); err != nil {
		return nil, err
	}
	answer, err := readSealed(conn, keys, wire.MsgAnswer)
	if err != nil {
		return nil, err
	}
	res := &Result{Path: pathRelay, Bytes: meta.Size}
	var out io.Writer = conn
	var direct *p2p.Stream
	if peer != nil && len(answer) > 0 {
		opts.log("Trying direct peer-to-peer connection...")
		if err := peer.SetAnswer(answer); err == nil {
			if s, err := peer.Wait(ctx, opts.directTimeout()); err == nil {
				direct, out = s, s
				res.Path, res.Route = pathDirect, peer.Route()
			}
		}
		if res.Path != pathDirect {
			opts.log("Direct connection didn't open (candidates %s).", peer.Candidates())
			opts.log("Likely a VPN, a strict/symmetric NAT (mobile, CGNAT) or a firewall blocking UDP. Falling back.")
		}
	}
	if err := sendSealed(conn, keys, wire.MsgPath, []byte(res.Path)); err != nil {
		return nil, err
	}
	opts.log("%s", describePath(res))

	// The receiver's next message is its final verdict. Read it in the
	// background so we notice right away if it aborts mid-transfer.
	type reply struct {
		pt  []byte
		err error
	}
	replyc := make(chan reply, 1)
	go func() {
		pt, err := readSealed(conn, keys, wire.MsgAck)
		replyc <- reply{pt, err}
	}()

	streamc := make(chan error, 1)
	hasher := sha256.New()
	go func() {
		sw, err := crypto.NewStreamWriter(keys.Data, out)
		if err != nil {
			streamc <- err
			return
		}
		if _, err := io.Copy(io.MultiWriter(sw, hasher, opts.progress(meta.Size, "sending")), f); err != nil {
			streamc <- err
			return
		}
		if err := sw.Close(); err != nil {
			streamc <- err
			return
		}
		direct.Flush(30 * time.Second)
		streamc <- nil
	}()

	select {
	case err := <-streamc:
		if err != nil {
			return nil, fmt.Errorf("sending: %w", err)
		}
	case r := <-replyc:
		if peer != nil {
			peer.Close()
		}
		if r.err != nil {
			return nil, r.err
		}
		return nil, errors.New("receiver stopped the transfer early")
	}

	res.SHA256 = hex.EncodeToString(hasher.Sum(nil))
	if err := sendSealed(conn, keys, wire.MsgDone, []byte(res.SHA256)); err != nil {
		return nil, err
	}
	opts.log("Waiting for receiver to verify...")
	r := <-replyc
	if r.err != nil {
		return nil, r.err
	}
	if string(r.pt) != "ok" {
		return nil, fmt.Errorf("receiver reported: %s", r.pt)
	}
	return res, nil
}

func (o *Options) directTimeout() time.Duration {
	if o.DirectTimeout > 0 {
		return o.DirectTimeout
	}
	return 10 * time.Second
}

func describePath(r *Result) string {
	if r.Path == pathDirect {
		if r.Route != "" {
			return "Connected directly (peer-to-peer: " + r.Route + ")"
		}
		return "Connected directly (peer-to-peer)"
	}
	return "Using relay (still end-to-end encrypted)"
}

func reserveRoom(ctx context.Context, opts Options) (*relayclient.Conn, string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		code, err := codegen.Generate()
		if err != nil {
			return nil, "", err
		}
		room, _ := codegen.Nameplate(code)
		conn, _, err := relayclient.Dial(ctx, opts.Relay, room, "send", opts.Log)
		if errors.Is(err, relayclient.ErrRoomInUse) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return conn, code, nil
	}
	return nil, "", errors.New("relay is crowded, could not get a free code; try again")
}

func makeOffer(ctx context.Context, opts Options) (*p2p.Peer, []byte, error) {
	peer, err := p2p.New(opts.p2pConfig())
	if err != nil {
		return nil, nil, err
	}
	offer, err := peer.Offer(ctx)
	if err != nil {
		peer.Close()
		return nil, nil, err
	}
	return peer, offer, nil
}

// -------------------------------------------------------------- receiver ---

// Receive downloads into outPath (or the sender's file name in the current
// directory when empty). accept, if set, may decline after seeing metadata.
func Receive(ctx context.Context, opts Options, code, outPath string, accept func(Meta, string) bool) (*Result, error) {
	code = codegen.Normalize(code)
	room, err := codegen.Nameplate(code)
	if err != nil {
		return nil, err
	}
	conn, _, err := relayclient.Dial(ctx, opts.Relay, room, "recv", opts.Log)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	keys, err := runPake(conn, code, opts.Ekey, 1)
	if err != nil {
		return nil, err
	}
	metaJSON, err := readSealed(conn, keys, wire.MsgMeta)
	if errors.Is(err, crypto.ErrAuth) {
		wire.WriteMsg(conn, wire.MsgError, []byte("wrong code"))
		return nil, ErrWrongCode
	}
	if err != nil {
		return nil, err
	}
	var meta Meta
	if err := json.Unmarshal(metaJSON, &meta); err != nil {
		return nil, fmt.Errorf("bad metadata: %w", err)
	}
	name, err := safeName(meta.Name)
	if err != nil || meta.Size < 0 {
		wire.WriteMsg(conn, wire.MsgError, []byte("unsafe file name"))
		return nil, fmt.Errorf("refusing transfer: %v", err)
	}
	dest := outPath
	if dest == "" {
		dest = uniquePath(name)
	} else if _, err := os.Stat(dest); err == nil {
		wire.WriteMsg(conn, wire.MsgError, []byte("receiver's output path already exists"))
		return nil, fmt.Errorf("%s already exists; choose another --output", dest)
	}
	if accept != nil && !accept(meta, dest) {
		sendSealed(conn, keys, wire.MsgAck, []byte("reject"))
		return nil, ErrRejected
	}

	// Write to a temp file first; only a fully verified file gets its real name.
	tmpDir := filepath.Dir(dest)
	if meta.IsDir {
		tmpDir = ""
	}
	tmp, err := os.CreateTemp(tmpDir, ".qshare-*.part")
	if err != nil {
		wire.WriteMsg(conn, wire.MsgError, []byte("receiver can't write output"))
		return nil, err
	}
	keep := false
	defer func() {
		tmp.Close()
		if !keep || meta.IsDir {
			os.Remove(tmp.Name())
		}
	}()

	if err := sendSealed(conn, keys, wire.MsgAck, []byte("accept")); err != nil {
		return nil, err
	}

	offer, err := readSealed(conn, keys, wire.MsgOffer)
	if err != nil {
		return nil, err
	}
	var peer *p2p.Peer
	var answer []byte
	if len(offer) > 0 && !opts.RelayOnly {
		peer, err = p2p.New(opts.p2pConfig())
		if err == nil {
			answer, err = peer.Answer(ctx, offer)
		}
		if err != nil {
			opts.log("Direct connection unavailable (%v); using relay.", err)
			if peer != nil {
				peer.Close()
			}
			peer, answer = nil, nil
		}
	}
	if peer != nil {
		defer peer.Close()
	}
	if err := sendSealed(conn, keys, wire.MsgAnswer, answer); err != nil {
		return nil, err
	}
	path, err := readSealed(conn, keys, wire.MsgPath)
	if err != nil {
		return nil, err
	}
	res := &Result{Path: string(path), Bytes: meta.Size}
	var in io.Reader = conn
	switch res.Path {
	case pathRelay:
	case pathDirect:
		if peer == nil {
			return nil, errors.New("protocol error: sender chose direct path we never offered")
		}
		s, err := peer.Wait(ctx, 15*time.Second)
		if err != nil {
			wire.WriteMsg(conn, wire.MsgError, []byte("direct connection failed on receiver side"))
			return nil, fmt.Errorf("direct connection: %w", err)
		}
		in, res.Route = s, peer.Route()
	default:
		return nil, fmt.Errorf("protocol error: unknown path %q", path)
	}
	opts.log("%s", describePath(res))

	fail := func(err error) (*Result, error) {
		wire.WriteMsg(conn, wire.MsgError, []byte("receiver: "+err.Error()))
		return nil, err
	}
	sr, err := crypto.NewStreamReader(keys.Data, in)
	if err != nil {
		return fail(err)
	}
	hasher := sha256.New()
	label := "receiving"
	if meta.IsDir {
		label = "receiving (zipped folder)"
	}
	// Read at most one byte more than announced so oversize streams are caught.
	n, err := io.Copy(io.MultiWriter(tmp, hasher, opts.progress(meta.Size, label)), io.LimitReader(sr, meta.Size+1))
	if err != nil {
		return fail(err)
	}
	if n != meta.Size {
		return fail(fmt.Errorf("size mismatch: expected %d bytes, got %d", meta.Size, n))
	}
	if _, err := io.Copy(io.Discard, sr); err != nil { // must end with an authenticated final chunk
		return fail(err)
	}
	res.SHA256 = hex.EncodeToString(hasher.Sum(nil))
	want, err := readSealed(conn, keys, wire.MsgDone)
	if err != nil {
		return nil, err
	}
	if string(want) != res.SHA256 {
		return fail(errors.New("sha256 mismatch"))
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if meta.IsDir {
		if err := archive.Unzip(tmp.Name(), dest); err != nil {
			return fail(fmt.Errorf("unzip: %w", err))
		}
	} else {
		if err := os.Rename(tmp.Name(), dest); err != nil {
			return fail(err)
		}
		keep = true
	}
	res.SavedAs = dest
	if err := sendSealed(conn, keys, wire.MsgAck, []byte("ok")); err != nil {
		return nil, err
	}
	return res, nil
}

// safeName keeps only the final element of the sender's file name. It uses
// the slash-only "path" package (not "path/filepath") so the result is the
// same on every OS, and replaces characters Windows forbids in file names
// (":" would otherwise write an NTFS alternate data stream).
func safeName(name string) (string, error) {
	base := path.Base(path.Clean("/" + strings.ReplaceAll(name, "\\", "/")))
	if base == "/" || base == "." || base == ".." || base == "" || strings.ContainsRune(base, 0) {
		return "", fmt.Errorf("unsafe file name %q", name)
	}
	base = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, base)
	return base, nil
}

// uniquePath returns name, or "name (1).ext", "name (2).ext", ... if taken.
func uniquePath(name string) string {
	if _, err := os.Lstat(name); os.IsNotExist(err) {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		p := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return p
		}
	}
}

// ----------------------------------------------------------------- shared ---

// runPake performs a 2-message PAKE (role 0 = sender, 1 = receiver).
func runPake(rw io.ReadWriter, code, ekey string, role int) (crypto.Keys, error) {
	p, err := pake.InitCurve([]byte(code), role, "p256")
	if err != nil {
		return crypto.Keys{}, err
	}
	if role == 0 {
		if err := wire.WriteMsg(rw, wire.MsgPake, p.Bytes()); err != nil {
			return crypto.Keys{}, err
		}
		msg, err := wire.Expect(rw, wire.MsgPake)
		if err != nil {
			return crypto.Keys{}, err
		}
		if err := p.Update(msg); err != nil {
			return crypto.Keys{}, fmt.Errorf("pake: %w", err)
		}
	} else {
		msg, err := wire.Expect(rw, wire.MsgPake)
		if err != nil {
			return crypto.Keys{}, err
		}
		if err := p.Update(msg); err != nil {
			return crypto.Keys{}, fmt.Errorf("pake: %w", err)
		}
		if err := wire.WriteMsg(rw, wire.MsgPake, p.Bytes()); err != nil {
			return crypto.Keys{}, err
		}
	}
	sk, err := p.SessionKey()
	if err != nil {
		return crypto.Keys{}, fmt.Errorf("pake: %w", err)
	}
	return crypto.DeriveKeys(sk, ekey)
}

func sendSealed(w io.Writer, k crypto.Keys, typ byte, pt []byte) error {
	ct, err := crypto.Seal(k.Control, pt)
	if err != nil {
		return err
	}
	return wire.WriteMsg(w, typ, ct)
}

func readSealed(r io.Reader, k crypto.Keys, typ byte) ([]byte, error) {
	ct, err := wire.Expect(r, typ)
	if err != nil {
		return nil, err
	}
	return crypto.Open(k.Control, ct)
}
