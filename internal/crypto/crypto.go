// Package crypto holds qshare's key schedule and the two encryption formats:
//
//  1. Control messages (metadata, WebRTC offers, acks): AES-256-GCM with a
//     random 96-bit nonce per message. Few messages, so random nonces are safe.
//  2. The file stream: AES-256-GCM in a "STREAM" construction. Each chunk uses
//     a counter as its nonce and authenticates a "final" flag, so the receiver
//     detects tampering, reordering, dropped chunks AND truncation.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
)

// Keys are derived from the PAKE session key. Using separate keys for separate
// purposes means a nonce can never be reused across the two formats.
type Keys struct {
	Control []byte // random-nonce AEAD, both directions
	Data    []byte // counter-nonce STREAM, sender -> receiver only
}

// DeriveKeys expands the PAKE session key (and the optional extra key) with HKDF-SHA256.
func DeriveKeys(sessionKey []byte, ekey string) (Keys, error) {
	salt := sha256.Sum256([]byte("qshare-v2|ekey|" + ekey))
	ctrl, err := hkdf.Key(sha256.New, sessionKey, salt[:], "qshare-v2 control", 32)
	if err != nil {
		return Keys{}, err
	}
	data, err := hkdf.Key(sha256.New, sessionKey, salt[:], "qshare-v2 data", 32)
	if err != nil {
		return Keys{}, err
	}
	return Keys{Control: ctrl, Data: data}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// ErrAuth means decryption failed: wrong key or tampered data.
var ErrAuth = errors.New("authentication failed (wrong code/--ekey, or data was tampered with)")

// Seal encrypts a control message: nonce || ciphertext+tag.
func Seal(key, plaintext []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

// Open decrypts a control message produced by Seal.
func Open(key, msg []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(msg) < gcm.NonceSize()+gcm.Overhead() {
		return nil, fmt.Errorf("control message too short: %w", ErrAuth)
	}
	pt, err := gcm.Open(nil, msg[:gcm.NonceSize()], msg[gcm.NonceSize():], nil)
	if err != nil {
		return nil, ErrAuth
	}
	return pt, nil
}
