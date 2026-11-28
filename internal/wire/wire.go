// Package wire defines the small framed protocol the two peers speak through
// the relay, plus a line reader for the relay's status lines.
//
// Frame: [1 byte type][4 byte big-endian length][payload]
//
// Every read here consumes exactly the bytes of one frame or line. That
// matters: the file stream follows these messages on the same connection, so
// a buffered reader that "reads ahead" would swallow the start of the file.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	MsgPake   byte = 1 // PAKE message (plaintext; safe to expose by design)
	MsgMeta   byte = 2 // encrypted file metadata (sender -> receiver)
	MsgAck    byte = 3 // encrypted "accept"/"reject"/"ok" (receiver -> sender)
	MsgOffer  byte = 4 // encrypted WebRTC offer, empty = direct disabled
	MsgAnswer byte = 5 // encrypted WebRTC answer, empty = direct disabled
	MsgPath   byte = 6 // encrypted "direct" or "relay"
	MsgDone   byte = 7 // encrypted sha256 of the plaintext file
	MsgError  byte = 8 // plaintext error string (used when keys don't match)
)

// MaxPayload bounds a control frame. SDP offers are a few KB.
const MaxPayload = 1 << 20

func WriteMsg(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxPayload {
		return fmt.Errorf("message too large: %d bytes", len(payload))
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	_, err := w.Write(buf)
	return err
}

func ReadMsg(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxPayload {
		return 0, nil, fmt.Errorf("message too large: %d bytes", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// PeerError is an error reported by the other side.
type PeerError struct{ Msg string }

func (e *PeerError) Error() string { return "peer: " + e.Msg }

// Expect reads one message and checks its type. A MsgError from the peer is
// turned into a *PeerError.
func Expect(r io.Reader, want byte) ([]byte, error) {
	typ, payload, err := ReadMsg(r)
	if err != nil {
		return nil, err
	}
	if typ == MsgError {
		return nil, &PeerError{Msg: string(payload)}
	}
	if typ != want {
		return nil, fmt.Errorf("protocol error: expected message %d, got %d", want, typ)
	}
	return payload, nil
}

// ReadLine reads one '\n'-terminated line one byte at a time, so it never
// consumes bytes past the newline.
func ReadLine(r io.Reader) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for len(line) < 512 {
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
	return "", errors.New("line too long")
}
