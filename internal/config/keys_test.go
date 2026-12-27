package config

import (
	"os"
	"testing"
)

func TestParseKeysConfig(t *testing.T) {
	tomlText := `
[[accounts]]
name = "x"
imap = "imap.example.com:993"
smtp = "smtp.example.com:465"
user = "a@b.c"

[keys.inbox]
go_back = "j"
open_email = ["enter", "ç"]
`
	path := t.TempDir() + "/config.toml"
	if err := os.WriteFile(path, []byte(tomlText), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := parseKeysConfig(path)
	inbox := keys["inbox"]
	if got := inbox["go_back"]; len(got) != 1 || got[0] != "j" {
		t.Fatalf("go_back = %v", got)
	}
	if got := inbox["open_email"]; len(got) != 2 || got[1] != "ç" {
		t.Fatalf("open_email = %v", got)
	}
	if len(keys) != 1 {
		t.Fatalf("unexpected contexts: %v", keys)
	}
}

func TestParseKeysConfig_Absent(t *testing.T) {
	tomlText := `
[[accounts]]
name = "x"
imap = "imap.example.com:993"
smtp = "smtp.example.com:465"
user = "a@b.c"
`
	path := t.TempDir() + "/config.toml"
	if err := os.WriteFile(path, []byte(tomlText), 0o600); err != nil {
		t.Fatal(err)
	}
	if keys := parseKeysConfig(path); keys != nil {
		t.Fatalf("absent [keys] should yield nil, got %v", keys)
	}
}

func TestNormalizeBinding(t *testing.T) {
	if got, err := normalizeBinding("j"); err != nil || len(got) != 1 || got[0] != "j" {
		t.Fatalf("scalar binding: %v %v", got, err)
	}
	if got, err := normalizeBinding([]any{"enter", "ç"}); err != nil || len(got) != 2 || got[1] != "ç" {
		t.Fatalf("list binding: %v %v", got, err)
	}
	if _, err := normalizeBinding(""); err == nil {
		t.Fatal("empty scalar should error")
	}
	if _, err := normalizeBinding(42); err == nil {
		t.Fatal("non-string binding should error")
	}
}
