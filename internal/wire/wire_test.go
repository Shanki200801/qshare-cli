package wire

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// Regression test for the v1 relay bug: a buffered reader consumed bytes
// after the handshake line, corrupting the start of the file.
func TestReadLineDoesNotOverRead(t *testing.T) {
	r := bytes.NewReader([]byte("PAIRED\nFILEBYTES"))
	line, err := ReadLine(r)
	if err != nil || line != "PAIRED" {
		t.Fatalf("got %q, %v", line, err)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "FILEBYTES" {
		t.Fatalf("over-read: rest = %q", rest)
	}
}

func TestMsgRoundTripAndPeerError(t *testing.T) {
	var buf bytes.Buffer
	WriteMsg(&buf, MsgMeta, []byte("abc"))
	WriteMsg(&buf, MsgError, []byte("wrong code"))
	WriteMsg(&buf, MsgAck, nil)
	buf.WriteString("tail")

	if p, err := Expect(&buf, MsgMeta); err != nil || string(p) != "abc" {
		t.Fatalf("got %q, %v", p, err)
	}
	var pe *PeerError
	if _, err := Expect(&buf, MsgAck); !errors.As(err, &pe) || pe.Msg != "wrong code" {
		t.Fatalf("want PeerError, got %v", err)
	}
	if _, err := Expect(&buf, MsgPath); err == nil {
		t.Fatal("want type mismatch error")
	}
	if buf.String() != "tail" {
		t.Fatalf("over-read: %q", buf.String())
	}
}
