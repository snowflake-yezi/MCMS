package receiveconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPasswordVerification(t *testing.T) {
	hash := HashPassword("password")
	if !Verify("password", hash) || Verify("wrong", hash) {
		t.Fatal("incorrect password verification")
	}
	for _, bad := range []string{"", "invalid", "short.AAAA", "abcdefghijklmnop.%%%"} {
		if Verify("password", bad) {
			t.Fatal("accepted malformed hash", bad)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, id := range []string{"", "user-123"} {
		cfg := Config{Users: []User{{ID: id, Name: "Admin", Hash: "hash", Mailboxes: []string{"a@example.org"}}}, Mailboxes: []Mailbox{{Address: "a@example.org", Password: "password"}}}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"id"`) != (id != "") {
			t.Fatal(string(raw))
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := Load(path)
		if err != nil || !reflect.DeepEqual(got, cfg) {
			t.Fatal(got, err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"mailboxes":[{"address":" A@B.test ","password":"p"}],"users":[{"name":"user","hash":"h","mailboxes":[" a@B.TEST"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.Mailboxes[0].Address != "a@b.test" || got.Users[0].Mailboxes[0] != "a@b.test" {
		t.Fatal(got, err)
	}
	for _, raw := range []string{
		`{"mailboxes":[{"address":"a@b.test","password":"p"},{"address":" A@B.TEST ","password":"p"}]}`,
		`{`,
		`{"mailboxes":[{"address":"invalid","password":"p"}]}`,
		`{"mailboxes":[{"address":"a@b"}]}`,
		`{"users":[{"name":"x","hash":"h","mailboxes":["unknown@box"]}]}`,
		`{"users":[{"name":"x","hash":"a"},{"name":"X","hash":"b"}]}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatal("accepted", raw)
		}
	}
}
