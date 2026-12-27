// Package hmackey holds the key that keys the digest of a Worker's
// revision, and creates it once the manager is elected.
package hmackey

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sync"
)

// Size is the length of the key in bytes.
const Size = 32

// SecretName is the name of the Secret that holds the key.
// #nosec G101 -- Kubernetes Secret object name constant, not a credential.
const SecretName = "kworkerd-hmac-key"

// KeyEntry is the entry of the Secret that holds the key.
const KeyEntry = "key"

// NewKey returns a new random key.
func NewKey() ([]byte, error) {
	key := make([]byte, Size)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

// Digest returns the hex HMAC-SHA256 of the parts under the key. Each
// part is written with the length of its UTF-8 form in front, so that no
// separator is assumed and two sequences of parts that concatenate to the
// same string still digest differently.
func Digest(key []byte, parts ...string) string {
	mac := hmac.New(sha256.New, key)
	var length [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		mac.Write(length[:])
		mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// Holder holds the key once it exists. Its zero value holds no key.
type Holder struct {
	mu  sync.RWMutex
	key []byte
}

// Set holds a key. The key must have Size bytes.
func (h *Holder) Set(key []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.key = append([]byte(nil), key...)
}

// Digest returns the digest of the parts under the key, or an error while
// the key does not exist.
func (h *Holder) Digest(parts ...string) (string, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.key) != Size {
		return "", ErrNoKey
	}
	return Digest(h.key, parts...), nil
}

// Ready reports whether the key exists.
func (h *Holder) Ready() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.key) == Size
}

// ErrNoKey is returned while the key does not exist.
var ErrNoKey = errors.New("the HMAC key does not exist yet")
