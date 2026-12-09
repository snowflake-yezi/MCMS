package secretbox

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptDecryptAndRotation(t *testing.T) {
	k1 := bytes.Repeat([]byte{0x11}, 32)
	k2 := bytes.Repeat([]byte{0x22}, 32)

	box1, err := New(k1)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box1.Encrypt("super-secret-relay-pass")
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(sealed) || strings.Contains(sealed, "super-secret") {
		t.Fatalf("unexpected ciphertext: %q", sealed)
	}

	plain, rotate, err := box1.Decrypt(sealed)
	if err != nil || rotate || plain != "super-secret-relay-pass" {
		t.Fatalf("decrypt with primary failed: plain=%q rotate=%v err=%v", plain, rotate, err)
	}

	// Literal plaintext starting with enc:v1: must still be encrypted cleanly.
	tricky := "enc:v1:user-typed-password"
	sealedTricky, err := box1.Encrypt(tricky)
	if err != nil {
		t.Fatal(err)
	}
	if sealedTricky == tricky {
		t.Fatal("Encrypt skipped plaintext starting with prefix")
	}
	plainTricky, rotate, err := box1.Decrypt(sealedTricky)
	if err != nil || rotate || plainTricky != tricky {
		t.Fatalf("decrypt tricky failed: plain=%q rotate=%v err=%v", plainTricky, rotate, err)
	}

	// Legacy plaintext transparently decrypts with needsReencrypt=true.
	legacy, rotate, err := box1.Decrypt("legacy-plain-password")
	if err != nil || !rotate || legacy != "legacy-plain-password" {
		t.Fatalf("legacy decrypt failed: plain=%q rotate=%v err=%v", legacy, rotate, err)
	}

	// Rotate from k1 -> k2.
	box2, err := New(k2, k1)
	if err != nil {
		t.Fatal(err)
	}
	plain, rotate, err = box2.Decrypt(sealed)
	if err != nil || !rotate || plain != "super-secret-relay-pass" {
		t.Fatalf("rotated decrypt failed: plain=%q rotate=%v err=%v", plain, rotate, err)
	}
	resealed, err := box2.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	plain, rotate, err = box2.Decrypt(resealed)
	if err != nil || rotate || plain != "super-secret-relay-pass" {
		t.Fatalf("re-encrypted decrypt failed: plain=%q rotate=%v err=%v", plain, rotate, err)
	}

	// Wrong key fails cleanly.
	boxWrong, err := New(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := boxWrong.Decrypt(resealed); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed, got %v", err)
	}

	// Nil box cannot decrypt encrypted value, passes plaintext through.
	var nilBox *Box
	if v, err := nilBox.Encrypt("abc"); err != nil || v != "abc" {
		t.Fatalf("nil encrypt failed: %q %v", v, err)
	}
	if _, _, err := nilBox.Decrypt(resealed); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed on nil box, got %v", err)
	}
}

func TestLoadFromEnvOrFile(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "secrets.key")
	t.Setenv("TEST_MCMS_KEY", "")
	t.Setenv("TEST_MCMS_KEY_PREV", "")
	t.Setenv("MCMS_SECRETS_KEY_FILE", "")
	t.Setenv("MCMS_RECEIVE_CONFIG", "")

	// Auto-generates key file when fallback path given.
	boxA, err := LoadFromEnvOrFile("TEST_MCMS_KEY", "TEST_MCMS_KEY_PREV", keyPath)
	if err != nil || boxA == nil {
		t.Fatalf("LoadFromEnvOrFile failed: box=%v err=%v", boxA, err)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(decoded) != 32 {
		t.Fatalf("expected 32-byte hex key, got %q (%v)", string(raw), err)
	}

	// Second load reuses the same key file without overwriting.
	boxB, err := LoadFromEnvOrFile("TEST_MCMS_KEY", "TEST_MCMS_KEY_PREV", keyPath)
	if err != nil || boxB == nil {
		t.Fatalf("second load failed: %v", err)
	}
	sealed, err := boxA.Encrypt("hello-world")
	if err != nil {
		t.Fatal(err)
	}
	plain, rotate, err := boxB.Decrypt(sealed)
	if err != nil || rotate || plain != "hello-world" {
		t.Fatalf("second box failed to decrypt: plain=%q rotate=%v err=%v", plain, rotate, err)
	}

	// Env var takes precedence and supports previous key rotation.
	t.Setenv("TEST_MCMS_KEY", hex.EncodeToString(bytes.Repeat([]byte{0xaa}, 32)))
	t.Setenv("TEST_MCMS_KEY_PREV", strings.TrimSpace(string(raw)))
	boxEnv, err := LoadFromEnvOrFile("TEST_MCMS_KEY", "TEST_MCMS_KEY_PREV", keyPath)
	if err != nil || boxEnv == nil {
		t.Fatalf("env load failed: %v", err)
	}
	plain, rotate, err = boxEnv.Decrypt(sealed)
	if err != nil || !rotate || plain != "hello-world" {
		t.Fatalf("env rotation decrypt failed: plain=%q rotate=%v err=%v", plain, rotate, err)
	}
}
