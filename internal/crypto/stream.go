package crypto

import (
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ChunkSize is the plaintext size of each encrypted chunk.
const ChunkSize = 64 * 1024

// Wire format of one chunk:
//
//	[1 byte flag][4 byte big-endian ciphertext length][ciphertext+16 byte tag]
//
// nonce = 4 zero bytes || 8 byte big-endian chunk counter
// AAD   = the flag byte (1 on the last chunk, 0 otherwise)
//
// Because the counter is implicit, swapping, replaying or dropping a chunk makes
// the next Open fail. Because the final flag is authenticated, an attacker can't
// cut the stream short and make it look complete: the receiver only accepts EOF
// after a chunk that authenticated as final.
const (
	flagMore  byte = 0
	flagFinal byte = 1
	headerLen      = 5
)

func chunkNonce(counter uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], counter)
	return n
}

// StreamWriter encrypts everything written to it into chunks. Close MUST be
// called to emit the final chunk.
type StreamWriter struct {
	aead    cipher.AEAD
	w       io.Writer
	buf     []byte
	counter uint64
	closed  bool
}

func NewStreamWriter(key []byte, w io.Writer) (*StreamWriter, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return &StreamWriter{aead: aead, w: w, buf: make([]byte, 0, ChunkSize)}, nil
}

func (s *StreamWriter) Write(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("write to closed stream")
	}
	written := 0
	for len(p) > 0 {
		n := copy(s.buf[len(s.buf):cap(s.buf)], p)
		s.buf = s.buf[:len(s.buf)+n]
		p = p[n:]
		written += n
		// Only flush a full buffer when more data follows; the last chunk is
		// always emitted by Close so it can carry the final flag.
		if len(s.buf) == ChunkSize && len(p) > 0 {
			if err := s.flush(flagMore); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

// Close writes the remaining buffered data as the final chunk (possibly empty).
func (s *StreamWriter) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.flush(flagFinal)
}

func (s *StreamWriter) flush(flag byte) error {
	ct := s.aead.Seal(nil, chunkNonce(s.counter), s.buf, []byte{flag})
	s.counter++
	s.buf = s.buf[:0]
	frame := make([]byte, headerLen+len(ct))
	frame[0] = flag
	binary.BigEndian.PutUint32(frame[1:headerLen], uint32(len(ct)))
	copy(frame[headerLen:], ct)
	_, err := s.w.Write(frame)
	return err
}

// StreamReader decrypts a stream produced by StreamWriter. It returns io.EOF
// only after an authenticated final chunk, and io.ErrUnexpectedEOF if the
// underlying reader ends first.
type StreamReader struct {
	aead    cipher.AEAD
	r       io.Reader
	counter uint64
	plain   []byte
	done    bool
	hdr     [headerLen]byte
}

func NewStreamReader(key []byte, r io.Reader) (*StreamReader, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return &StreamReader{aead: aead, r: r}, nil
}

func (s *StreamReader) Read(p []byte) (int, error) {
	for len(s.plain) == 0 {
		if s.done {
			return 0, io.EOF
		}
		if err := s.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.plain)
	s.plain = s.plain[n:]
	return n, nil
}

func (s *StreamReader) next() error {
	if _, err := io.ReadFull(s.r, s.hdr[:]); err != nil {
		if err == io.EOF {
			return fmt.Errorf("transfer truncated: %w", io.ErrUnexpectedEOF)
		}
		return err
	}
	flag := s.hdr[0]
	if flag != flagMore && flag != flagFinal {
		return fmt.Errorf("bad chunk flag %d: %w", flag, ErrAuth)
	}
	n := binary.BigEndian.Uint32(s.hdr[1:])
	if n > ChunkSize+uint32(s.aead.Overhead()) {
		return fmt.Errorf("chunk too large (%d bytes)", n)
	}
	ct := make([]byte, n)
	if _, err := io.ReadFull(s.r, ct); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return fmt.Errorf("transfer truncated: %w", err)
	}
	pt, err := s.aead.Open(ct[:0], chunkNonce(s.counter), ct, []byte{flag})
	if err != nil {
		return fmt.Errorf("chunk %d: %w", s.counter, ErrAuth)
	}
	s.counter++
	s.plain = pt
	s.done = flag == flagFinal
	return nil
}
