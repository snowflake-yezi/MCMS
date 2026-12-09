// Package secretbox provides AES-256-GCM authenticated encryption for credentials
// stored in PostgreSQL by MCMS, with seamless legacy plaintext migration and key rotation.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const prefix = "enc:v1:"

// ErrDecryptFailed is returned when an encrypted value cannot be decrypted with any configured key.
var ErrDecryptFailed = errors.New("cannot decrypt stored credential")

// Box encrypts credentials using the primary AES-256-GCM key and decrypts with
// the primary key or any configured previous keys for zero-downtime key rotation.
type Box struct {
	keys []cipher.AEAD
}

// New constructs a Box from a non-empty primary key and optional previous keys.
// Keys that are not 32 bytes are normalized to 32 bytes via SHA-256.
func New(primaryKey []byte, previousKeys ...[]byte) (*Box, error) {
	if len(primaryKey) == 0 {
		return nil, errors.New("secretbox primary key cannot be empty")
	}
	all := make([][]byte, 0, 1+len(previousKeys))
	all = append(all, primaryKey)
	all = append(all, previousKeys...)

	box := &Box{keys: make([]cipher.AEAD, 0, len(all))}
	for _, raw := range all {
		if len(raw) == 0 {
			continue
		}
		key := raw
		if len(key) != 32 {
			sum := sha256.Sum256(key)
			key = sum[:]
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		box.keys = append(box.keys, aead)
	}
	return box, nil
}

// Encrypt seals a non-empty plaintext string with the primary key.
// Empty strings are returned unchanged. When b is nil, plaintext is returned unchanged.
func (b *Box) Encrypt(plaintext string) (string, error) {
	if plaintext == "" || b == nil {
		return plaintext, nil
	}
	aead := b.keys[0]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return prefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// Decrypt unseals a stored credential.
// If the stored value does not carry the "enc:v1:" prefix, it is treated as legacy plaintext
// and returned with needsReencrypt=true so callers can re-encrypt on write or startup migration.
// If decrypted using a previous key, needsReencrypt is also true.
func (b *Box) Decrypt(stored string) (plaintext string, needsReencrypt bool, err error) {
	if stored == "" {
		return "", false, nil
	}
	raw, ok := strings.CutPrefix(stored, prefix)
	if !ok {
		return stored, true, nil
	}
	if b == nil {
		return "", false, ErrDecryptFailed
	}
	data, err := base64.RawStdEncoding.DecodeString(raw)
	if err != nil {
		return "", false, ErrDecryptFailed
	}
	for i, aead := range b.keys {
		n := aead.NonceSize()
		if len(data) < n+aead.Overhead() {
			break
		}
		plain, openErr := aead.Open(nil, data[:n], data[n:], nil)
		if openErr == nil {
			return string(plain), i != 0, nil
		}
	}
	return "", false, ErrDecryptFailed
}

// IsEncrypted reports whether stored carries the versioned secretbox prefix.
func IsEncrypted(stored string) bool {
	return strings.HasPrefix(stored, prefix)
}

func decodeKey(raw string) []byte {
	if k, err := hex.DecodeString(raw); err == nil && len(k) == 32 {
		return k
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if k, err := enc.DecodeString(raw); err == nil && len(k) == 32 {
			return k
		}
	}
	return []byte(raw)
}

// LoadFromEnvOrFile loads the primary key from envVar, falling back to MCMS_SECRETS_KEY_FILE,
// fallbackKeyFile, or "<dir of MCMS_RECEIVE_CONFIG>/secrets.key" (auto-generating a 0600 key file
// atomically outside PostgreSQL if it does not yet exist). Returns (nil, nil) if none is configured
// and prevEnvVar is also empty.
func LoadFromEnvOrFile(envVar, prevEnvVar, fallbackKeyFile string) (*Box, error) {
	raw := strings.TrimSpace(os.Getenv(envVar))
	prevRaw := ""
	if prevEnvVar != "" {
		prevRaw = strings.TrimSpace(os.Getenv(prevEnvVar))
	}
	if raw == "" {
		path := strings.TrimSpace(os.Getenv("MCMS_SECRETS_KEY_FILE"))
		if path == "" {
			path = strings.TrimSpace(fallbackKeyFile)
		}
		if path == "" {
			if config := strings.TrimSpace(os.Getenv("MCMS_RECEIVE_CONFIG")); config != "" {
				path = filepath.Join(filepath.Dir(config), "secrets.key")
			}
		}
		if path == "" {
			if prevRaw != "" {
				return nil, fmt.Errorf("%s is set without a primary secrets key (%s)", prevEnvVar, envVar)
			}
			return nil, nil
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if err = generateKeyFile(path); err != nil {
				return nil, err
			}
			data, err = os.ReadFile(path)
		}
		if err != nil {
			return nil, err
		}
		raw = strings.TrimSpace(string(data))
		if raw == "" {
			return nil, errors.New("empty secrets key file")
		}
	}
	var previous [][]byte
	if prevRaw != "" {
		for _, item := range strings.Split(prevRaw, ",") {
			if item = strings.TrimSpace(item); item != "" {
				previous = append(previous, decodeKey(item))
			}
		}
	}
	return New(decodeKey(raw), previous...)
}

// generateKeyFile writes and fsyncs a 32-byte hex key into a private temp file
// and atomically links it into place so concurrent readers never observe a partial file.
func generateKeyFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return fmt.Errorf("generate secrets key: %w", err)
	}
	encoded := hex.EncodeToString(key[:]) + "\n"

	tmp, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmpPath, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	return nil
}
