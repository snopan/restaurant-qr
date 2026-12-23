// Package tables signs the table id in each table's QR code, so a customer
// cannot order for a table by typing its name into the URL. A token is the
// table id, a dot and a truncated HMAC of it: "A1.Xk3v…".
//
// Rotating the key invalidates every printed code at once.
package tables

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// macBytes is how much of the HMAC a token keeps: 96 bits is far beyond
// guessing over the network, and keeps the QR code small.
const macBytes = 12

type Signer struct {
	key []byte
}

// NewSigner takes a key of at least 16 bytes.
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < 16 {
		return nil, errors.New("tables: key must be at least 16 bytes")
	}
	return &Signer{key: key}, nil
}

// LoadSigner reads a hex key from a file, e.g. made with
// `openssl rand -hex 32 > table.key`.
func LoadSigner(path string) (*Signer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := ParseSigner(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// ParseSigner takes a hex key, e.g. from an environment variable.
func ParseSigner(hexKey string) (*Signer, error) {
	key, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil {
		return nil, fmt.Errorf("key must be hex: %w", err)
	}
	return NewSigner(key)
}

// Token returns the token for a table id.
func (s *Signer) Token(table string) string {
	return table + "." + base64.RawURLEncoding.EncodeToString(s.mac(table))
}

// Verify returns the table a token names, if its signature is good.
func (s *Signer) Verify(token string) (string, bool) {
	i := strings.LastIndexByte(token, '.')
	if i <= 0 {
		return "", false
	}
	table, sig := token[:i], token[i+1:]
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(table)) {
		return "", false
	}
	return table, true
}

func (s *Signer) mac(table string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte("table:" + table))
	return m.Sum(nil)[:macBytes]
}
