// Package codegen creates and parses qshare transfer codes.
//
// A code looks like "417-amber-falcon-river":
//
//   - "417" is the nameplate: a public room number that tells the relay which
//     two clients to pair. The relay sees it, so it carries no secret.
//   - "amber-falcon-river" is the password: 3 words from a 256-word list
//     (24 bits). It never leaves the two machines. It is fed into a PAKE, so
//     an attacker (including the relay) gets exactly one online guess, which
//     succeeds with probability 1 in ~16.7 million and burns the code either way.
package codegen

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

const (
	// MaxNameplate bounds the room number. Small numbers keep codes short;
	// the relay rejects a nameplate already in use and the sender retries.
	MaxNameplate = 999
	// PasswordWords is how many words follow the nameplate.
	PasswordWords = 3
)

// Generate returns a fresh random code using crypto/rand.
func Generate() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(MaxNameplate))
	if err != nil {
		return "", err
	}
	parts := []string{strconv.FormatInt(n.Int64()+1, 10)}
	buf := make([]byte, PasswordWords)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for _, b := range buf {
		parts = append(parts, words[b])
	}
	return strings.Join(parts, "-"), nil
}

// Nameplate extracts and validates the room number from a code.
func Nameplate(code string) (string, error) {
	code = Normalize(code)
	parts := strings.Split(code, "-")
	if len(parts) < 2 {
		return "", errors.New("invalid code: expected something like 417-amber-falcon-river")
	}
	n, err := strconv.Atoi(parts[0])
	if err != nil || n < 1 || n > MaxNameplate {
		return "", fmt.Errorf("invalid code: %q is not a valid room number", parts[0])
	}
	return parts[0], nil
}

// Normalize trims spaces and lower-cases a code typed by a human.
func Normalize(code string) string {
	return strings.ToLower(strings.TrimSpace(code))
}
