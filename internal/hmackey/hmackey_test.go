package hmackey

import (
	"bytes"
	"strings"
	"testing"
)

func TestDigestIsStableAndKeyed(t *testing.T) {
	a, _ := NewKey()
	b, _ := NewKey()
	if bytes.Equal(a, b) {
		t.Fatal("two keys are equal")
	}
	if len(a) != Size {
		t.Fatalf("a key has %d bytes, want %d", len(a), Size)
	}
	first := Digest(a, "x", "y")
	if first != Digest(a, "x", "y") {
		t.Error("the digest of the same key and parts differs")
	}
	if first == Digest(b, "x", "y") {
		t.Error("the digest does not depend on the key")
	}
	if first == Digest(a, "x", "z") {
		t.Error("the digest does not depend on the parts")
	}
	if Digest(a, "ab", "c") == Digest(a, "a", "bc") {
		t.Error("the parts are not separated")
	}
	if len(first) != 64 || strings.ToLower(first) != first {
		t.Errorf("the digest is %q, want 64 lower-case hex characters", first)
	}
}

func TestHolderAnswersOnlyWithAKey(t *testing.T) {
	var h Holder
	if h.Ready() {
		t.Error("an empty holder is ready")
	}
	if _, err := h.Digest("x"); err == nil {
		t.Error("an empty holder digests")
	}
	key, _ := NewKey()
	h.Set(key)
	if !h.Ready() {
		t.Error("the holder is not ready after the key was set")
	}
	got, err := h.Digest("x")
	if err != nil || got != Digest(key, "x") {
		t.Errorf("the holder digests %q with error %v", got, err)
	}
	key[0] ^= 1
	if again, _ := h.Digest("x"); again != got {
		t.Error("the holder shares its key with the caller")
	}
}
