package secrets

import (
	"bytes"
	"crypto/rand"
	"testing"
)

func TestCipherRoundTripAndTamperDetection(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	c, err := NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher failed: %v", err)
	}

	aad := []byte("project-1:HARBOR_TOKEN")
	plaintext := []byte("super-secret-token-value")

	nonce1, ct1, err := c.Encrypt(plaintext, aad)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	nonce2, _, err := c.Encrypt(plaintext, aad)
	if err != nil {
		t.Fatalf("second Encrypt failed: %v", err)
	}
	if bytes.Equal(nonce1, nonce2) {
		t.Fatal("expected distinct random nonces per encryption")
	}

	decrypted, err := c.Decrypt(nonce1, ct1, aad)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("decrypted mismatch: got %q, want %q", decrypted, plaintext)
	}

	// Tampered AAD must fail authentication.
	if _, err := c.Decrypt(nonce1, ct1, []byte("project-2:HARBOR_TOKEN")); err == nil {
		t.Fatal("expected Decrypt to fail with mismatched AAD")
	}

	// Tampered ciphertext must fail authentication.
	ct1[0] ^= 0xFF
	if _, err := c.Decrypt(nonce1, ct1, aad); err == nil {
		t.Fatal("expected Decrypt to fail with tampered ciphertext")
	}
}

func TestCipherRejectsInvalidKeyLength(t *testing.T) {
	if _, err := NewCipher([]byte("too-short")); err == nil {
		t.Fatal("expected error for non-32-byte key")
	}
}
