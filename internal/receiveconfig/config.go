package receiveconfig

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/argon2"
)

type User struct {
	ID        string   `json:"id,omitempty"`
	Name      string   `json:"name"`
	Admin     bool     `json:"admin"`
	Hash      string   `json:"hash"`
	Mailboxes []string `json:"mailboxes"`
}
type Mailbox struct {
	Address  string `json:"address"`
	Login    string `json:"login"`
	Password string `json:"password"`
}
type Config struct {
	Users     []User    `json:"users"`
	Mailboxes []Mailbox `json:"mailboxes"`
}

func RandomString(size int) string {
	buffer := make([]byte, size)
	rand.Read(buffer)
	return base64.RawURLEncoding.EncodeToString(buffer)
}
func derive(password, salt string) []byte {
	return argon2.IDKey([]byte(password), []byte(salt), 2, 32*1024, 1, 32)
}
func passwordHash(password string) string {
	salt := RandomString(16)
	return salt + "." + base64.RawURLEncoding.EncodeToString(derive(password, salt))
}
func HashPassword(password string) string { return passwordHash(password) }

func Verify(password, hash string) bool {
	salt, sum, ok := strings.Cut(hash, ".")
	if !ok || len(salt) < 16 {
		return false
	}
	expected, err := base64.RawURLEncoding.DecodeString(sum)
	return err == nil && subtle.ConstantTimeCompare(derive(password, salt), expected) == 1
}
func Load(path string) (Config, error) {
	var config Config
	data, err := os.ReadFile(path)
	if err != nil {
		return config, err
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return config, errors.New("invalid receive configuration JSON")
	}
	addresses := make(map[string]bool)
	for i := range config.Mailboxes {
		box := &config.Mailboxes[i]
		box.Address = strings.ToLower(strings.TrimSpace(box.Address))
		parsed, err := mail.ParseAddress(box.Address)
		if err != nil || parsed.Address != box.Address || box.Password == "" || addresses[box.Address] {
			return config, errors.New("invalid or duplicate mailbox configuration")
		}
		addresses[box.Address] = true
	}
	names := make(map[string]bool)
	for _, user := range config.Users {
		name := strings.ToLower(strings.TrimSpace(user.Name))
		if name == "" || user.Name != strings.TrimSpace(user.Name) || names[name] || user.Hash == "" {
			return config, errors.New("invalid or duplicate web account")
		}
		names[name] = true
		for i, address := range user.Mailboxes {
			address = strings.ToLower(strings.TrimSpace(address))
			user.Mailboxes[i] = address
			if !addresses[address] {
				return config, errors.New("unknown mailbox in grant")
			}
		}
	}
	return config, nil
}
func writeNew(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}
func Init(dir, address string) error {
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address {
		return errors.New("specify a mailbox address")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	webPassword := RandomString(24)
	config := Config{Users: []User{{Name: "admin", Admin: true, Hash: passwordHash(webPassword)}}, Mailboxes: []Mailbox{{Address: address, Login: address, Password: RandomString(32)}}}
	jsonConfig, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "receive.json")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("receive configuration already exists or is inaccessible")
	}
	if err := writeNew(filepath.Join(dir, "web-login.txt"), []byte(fmt.Sprintf("username=admin\npassword=%s\n", webPassword))); err != nil {
		return err
	}
	return writeNew(filepath.Join(dir, "receive.json"), jsonConfig)
}
