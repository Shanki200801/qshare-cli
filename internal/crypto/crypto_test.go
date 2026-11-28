package crypto

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func key(t *testing.T) []byte {
	k := make([]byte, 32)
	rand.Read(k)
	return k
}

func encrypt(t *testing.T, k, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewStreamWriter(k, &buf)
	if err != nil {
		t.Fatal(err)
	}
	// Write in odd-sized pieces to exercise buffering across chunk borders.
	for len(data) > 0 {
		n := min(len(data), 7777)
		if _, err := w.Write(data[:n]); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStreamRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, ChunkSize - 1, ChunkSize, ChunkSize + 1, 3*ChunkSize + 5} {
		k := key(t)
		data := make([]byte, size)
		rand.Read(data)
		r, _ := NewStreamReader(k, bytes.NewReader(encrypt(t, k, data)))
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("size %d: data mismatch", size)
		}
	}
}

func TestStreamDetectsTruncation(t *testing.T) {
	k := key(t)
	data := make([]byte, 2*ChunkSize+10)
	ct := encrypt(t, k, data)
	// Drop the final chunk entirely: ciphertext of first two full chunks only.
	chunk := headerLen + ChunkSize + 16
	r, _ := NewStreamReader(k, bytes.NewReader(ct[:2*chunk]))
	if _, err := io.ReadAll(r); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("want truncation error, got %v", err)
	}
}

func TestStreamDetectsTamperAndReorder(t *testing.T) {
	k := key(t)
	data := make([]byte, 2*ChunkSize+10)
	ct := encrypt(t, k, data)

	flipped := bytes.Clone(ct)
	flipped[100] ^= 1
	r, _ := NewStreamReader(k, bytes.NewReader(flipped))
	if _, err := io.ReadAll(r); !errors.Is(err, ErrAuth) {
		t.Fatalf("tamper: want ErrAuth, got %v", err)
	}

	chunk := headerLen + ChunkSize + 16
	swapped := append(append(bytes.Clone(ct[chunk:2*chunk]), ct[:chunk]...), ct[2*chunk:]...)
	r, _ = NewStreamReader(k, bytes.NewReader(swapped))
	if _, err := io.ReadAll(r); !errors.Is(err, ErrAuth) {
		t.Fatalf("reorder: want ErrAuth, got %v", err)
	}

	// Mark a middle chunk as final to try to end the stream early.
	early := bytes.Clone(ct)
	early[0] = flagFinal
	r, _ = NewStreamReader(k, bytes.NewReader(early))
	if _, err := io.ReadAll(r); !errors.Is(err, ErrAuth) {
		t.Fatalf("forged final flag: want ErrAuth, got %v", err)
	}
}

func TestWrongKey(t *testing.T) {
	ct := encrypt(t, key(t), []byte("hello"))
	r, _ := NewStreamReader(key(t), bytes.NewReader(ct))
	if _, err := io.ReadAll(r); !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	msg, _ := Seal(key(t), []byte("meta"))
	if _, err := Open(key(t), msg); !errors.Is(err, ErrAuth) {
		t.Fatalf("control: want ErrAuth, got %v", err)
	}
}

func TestDeriveKeysEkey(t *testing.T) {
	sk := []byte("session")
	a, _ := DeriveKeys(sk, "")
	b, _ := DeriveKeys(sk, "x")
	if bytes.Equal(a.Control, b.Control) || bytes.Equal(a.Control, a.Data) {
		t.Fatal("keys must differ by ekey and by purpose")
	}
}
