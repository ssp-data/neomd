package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/sspaeti/neomd/internal/keyring"
	zalandokeyring "github.com/zalando/go-keyring"
)

func TestExpandEnv(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		envKey string
		envVal string
		want   string
	}{
		{"bare $VAR", "$MY_PASS", "MY_PASS", "secret", "secret"},
		{"braced ${VAR}", "${MY_PASS}", "MY_PASS", "secret", "secret"},
		{"embedded dollar", "literal$value", "", "", "literal$value"},
		{"multiple dollars", "pa$$word", "", "", "pa$$word"},
		{"empty string", "", "", "", ""},
		{"unset var bare", "$UNSET_NEOMD_VAR", "", "", ""},
		{"unset var braced", "${UNSET_NEOMD_VAR}", "", "", ""},
		{"bare $ alone", "$", "", "", ""},
		{"empty braced ${}", "${}", "", "", ""},
		{"whitespace trimmed", "  $MY_VAR  ", "MY_VAR", "trimmed", "trimmed"},
		{"$VAR with suffix", "$MY_VAR-suffix", "", "", ""},
		{"text before $VAR", "prefix-$MY_VAR", "", "", "prefix-$MY_VAR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envKey != "" {
				t.Setenv(tt.envKey, tt.envVal)
			}
			got := expandEnv(tt.input)
			if got != tt.want {
				t.Errorf("expandEnv(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("cannot determine home dir: %v", err)
	}
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"tilde prefix", "~/mail", filepath.Join(home, "mail")},
		{"bare tilde", "~", home},
		{"absolute path", "/absolute/path", "/absolute/path"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := expandPath(tt.input)
			if got != tt.want {
				t.Errorf("expandPath(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestTabLabels(t *testing.T) {
	tests := []struct {
		name      string
		tabOrder  []string
		wantFirst []string // check these labels appear at the start
	}{
		{
			"empty tab_order returns defaults",
			nil,
			[]string{"Inbox", "ToScreen", "Feed"},
		},
		{
			"custom order",
			[]string{"inbox", "feed"},
			[]string{"Inbox", "Feed"},
		},
		{
			"unknown key skipped",
			[]string{"inbox", "nonexistent", "feed"},
			[]string{"Inbox", "Feed"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := FoldersConfig{TabOrder: tt.tabOrder}
			got := f.TabLabels()
			if len(got) < len(tt.wantFirst) {
				t.Fatalf("got %d labels, want at least %d", len(got), len(tt.wantFirst))
			}
			for i, want := range tt.wantFirst {
				if got[i] != want {
					t.Errorf("TabLabels()[%d] = %q, want %q", i, got[i], want)
				}
			}
			// For the custom order cases the length should match exactly.
			if tt.tabOrder != nil {
				wantLen := 0
				for _, k := range tt.tabOrder {
					if _, ok := keyToLabel[k]; ok {
						wantLen++
					}
				}
				if len(got) != wantLen {
					t.Errorf("TabLabels() returned %d labels, want %d", len(got), wantLen)
				}
			}
		})
	}
}

// TestTabLabelsDraftsSpam — "drafts" and "spam" are tabs only when listed in
// tab_order (at that position); the default order leaves both off-tab.
func TestTabLabelsDraftsSpam(t *testing.T) {
	order := []string{"inbox", "drafts", "feed", "spam", "trash"}
	got := FoldersConfig{TabOrder: order}.TabLabels()
	if want := []string{"Inbox", "Drafts", "Feed", "Spam", "Trash"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("TabLabels() = %v, want %v", got, want)
	}
	for _, l := range (FoldersConfig{}).TabLabels() {
		if l == "Drafts" || l == "Spam" {
			t.Errorf("default order must not contain %q", l)
		}
	}
}

func TestAutoScreen(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }
	tests := []struct {
		name string
		val  *bool
		want bool
	}{
		{"nil defaults to true", nil, true},
		{"explicit false", boolPtr(false), false},
		{"explicit true", boolPtr(true), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := UIConfig{AutoScreenOnLoad: tt.val}
			if got := u.AutoScreen(); got != tt.want {
				t.Errorf("AutoScreen() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDraftBackups(t *testing.T) {
	tests := []struct {
		name  string
		count int
		want  int
	}{
		{"zero defaults to 20", 0, 20},
		{"explicit value", 5, 5},
		{"negative disables", -1, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := UIConfig{DraftBackupCount: tt.count}
			if got := u.DraftBackups(); got != tt.want {
				t.Errorf("DraftBackups() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestBulkThreshold(t *testing.T) {
	tests := []struct {
		name string
		val  int
		want int
	}{
		{"zero defaults to 10", 0, 10},
		{"explicit value", 5, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := UIConfig{BulkProgressThreshold: tt.val}
			if got := u.BulkThreshold(); got != tt.want {
				t.Errorf("BulkThreshold() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSignature(t *testing.T) {
	accountWithBoth := AccountConfig{Signature: SignatureConfig{Text: "acct-text", HTML: "<p>acct-html</p>"}}
	accountTextOnly := AccountConfig{Signature: SignatureConfig{Text: "acct-text"}}
	accountHTMLOnly := AccountConfig{Signature: SignatureConfig{HTML: "<p>acct-html</p>"}}
	accountEmpty := AccountConfig{}

	uiWithBlock := UIConfig{SignatureBlock: SignatureConfig{Text: "ui-text", HTML: "<p>ui-html</p>"}}
	uiLegacyOnly := UIConfig{Signature: "legacy-sig"}
	uiEmpty := UIConfig{}

	tests := []struct {
		name string
		cfg  *Config
		acct AccountConfig
		want SignatureConfig
	}{
		{"account block wins when populated", &Config{UI: uiWithBlock}, accountWithBoth, SignatureConfig{Text: "acct-text", HTML: "<p>acct-html</p>"}},
		{"account text-only does not leak ui html", &Config{UI: uiWithBlock}, accountTextOnly, SignatureConfig{Text: "acct-text"}},
		{"account html-only does not leak ui text", &Config{UI: uiWithBlock}, accountHTMLOnly, SignatureConfig{HTML: "<p>acct-html</p>"}},
		{"falls back to ui block when account empty", &Config{UI: uiWithBlock}, accountEmpty, SignatureConfig{Text: "ui-text", HTML: "<p>ui-html</p>"}},
		{"falls back to legacy ui.signature", &Config{UI: uiLegacyOnly}, accountEmpty, SignatureConfig{Text: "legacy-sig"}},
		{"all empty returns zero value", &Config{UI: uiEmpty}, accountEmpty, SignatureConfig{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.Signature(tt.acct); got != tt.want {
				t.Errorf("Signature() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLabelFor(t *testing.T) {
	// Custom IMAP folder names (e.g. HEY-style labels).
	fc := FoldersConfig{
		Inbox:      "INBOX",
		PaperTrail: "HEY/Paper Trail",
		Feed:       "Newsletters",
		Sent:       "Sent Items",
	}
	tests := []struct {
		imap, want string
	}{
		{"INBOX", "Inbox"},
		{"HEY/Paper Trail", "PaperTrail"},
		{"Newsletters", "Feed"},
		{"Sent Items", "Sent"},
		{"unknown-folder", "unknown-folder"}, // pass-through fallback
	}
	for _, tt := range tests {
		if got := fc.LabelFor(tt.imap); got != tt.want {
			t.Errorf("LabelFor(%q) = %q, want %q", tt.imap, got, tt.want)
		}
	}
}

func TestFolderAllowed_MatchesLabelAfterCustomIMAPName(t *testing.T) {
	// Regression: when notifications.folders = ["PaperTrail"] but
	// folders.papertrail = "HEY/Paper Trail", the caller must convert the
	// IMAP name to the label before calling FolderAllowed.
	fc := FoldersConfig{PaperTrail: "HEY/Paper Trail"}
	nc := NotificationsConfig{Folders: []string{"PaperTrail"}}

	if nc.FolderAllowed("HEY/Paper Trail") {
		t.Error("FolderAllowed should not match an IMAP name directly — caller must normalise to label first")
	}
	if !nc.FolderAllowed(fc.LabelFor("HEY/Paper Trail")) {
		t.Error("FolderAllowed should match after caller normalises via LabelFor")
	}
}

func TestLoad_MissingConfigCreatesDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "neomd", "config.toml")

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error from Load with missing config")
	}
	if !strings.Contains(err.Error(), "please fill in") {
		t.Errorf("error = %q, want it to contain %q", err.Error(), "please fill in")
	}
	if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
		t.Errorf("expected default config to be created at %s", path)
	}
}

func TestWriteDefault_FilePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	cfg := defaults()
	if err := writeDefault(path, cfg); err != nil {
		t.Fatalf("writeDefault() error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat error: %v", err)
	}
	mode := info.Mode().Perm()
	if mode != 0600 {
		t.Errorf("file mode = %04o, want 0600", mode)
	}
}

func TestExpandEnv_PasswordSafety(t *testing.T) {
	// Passwords containing dollar signs must never be mangled.
	dangerous := []string{"pa$$word", "s3cr3t$", "$not$a$var"}
	for _, pw := range dangerous {
		got := expandEnv(pw)
		if got != pw {
			t.Errorf("expandEnv(%q) = %q — password was mangled!", pw, got)
		}
	}
}

func TestLoad_ErrorMessageNoPassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	// Write syntactically invalid TOML that also contains a password-like string.
	password := "SuperSecret123!"
	content := `[account]
user = "test@example.com"
password = "` + password + `"
invalid toml here !!!
`
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write test config: %v", err)
	}

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error from Load with invalid TOML")
	}
	if strings.Contains(err.Error(), password) {
		t.Errorf("error message contains password %q — potential leak", password)
	}
}

func TestValidateHostPort(t *testing.T) {
	tests := []struct {
		addr    string
		wantErr bool
	}{
		{"imap.example.com:993", false},
		{"localhost:143", false},
		{"127.0.0.1:1143", false},
		{"mail.example.com:65535", false},
		// Invalid
		{"imap.example.com", true},       // no port
		{":993", true},                   // no host
		{"imap.example.com:0", true},     // port 0
		{"imap.example.com:99999", true}, // port > 65535
		{"imap.example.com:abc", true},   // non-numeric port
		{"", true},                       // empty
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			err := validateHostPort(tt.addr, "test", "imap")
			if (err != nil) != tt.wantErr {
				t.Errorf("validateHostPort(%q) error = %v, wantErr %v", tt.addr, err, tt.wantErr)
			}
		})
	}
}

func TestValidate_MissingAccount(t *testing.T) {
	cfg := &Config{}
	err := cfg.validate()
	if err == nil {
		t.Error("expected error for config with no accounts")
	}
}

func TestValidate_InvalidPort(t *testing.T) {
	cfg := &Config{
		Accounts: []AccountConfig{{
			Name: "Test",
			IMAP: "imap.example.com:99999",
			SMTP: "smtp.example.com:587",
			User: "test@example.com",
		}},
	}
	err := cfg.validate()
	if err == nil {
		t.Error("expected error for invalid IMAP port")
	}
	if !strings.Contains(err.Error(), "port") {
		t.Errorf("error should mention port, got: %v", err)
	}
}

func TestValidate_ValidConfig(t *testing.T) {
	cfg := &Config{
		Accounts: []AccountConfig{{
			Name: "Test",
			IMAP: "imap.example.com:993",
			SMTP: "smtp.example.com:587",
			User: "test@example.com",
		}},
	}
	err := cfg.validate()
	if err != nil {
		t.Errorf("valid config should not error, got: %v", err)
	}
}

// Regression for PR #39: from = "" loaded fine, the pre-send screen showed a
// blank From: line, and the failure only surfaced after the mail was written
// ("build message: invalid From address"). An empty from now falls back to
// user when that is a plain address, so existing configs keep starting.
func TestValidate_EmptyFromFallsBackToUser(t *testing.T) {
	cfg := &Config{
		Accounts: []AccountConfig{{
			Name: "Main",
			IMAP: "imap.example.com:993",
			SMTP: "smtp.example.com:587",
			User: "me@example.com",
		}},
	}
	if err := cfg.validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cfg.Accounts[0].From; got != "me@example.com" {
		t.Errorf("From = %q, want fallback to user", got)
	}
}

// No fallback possible (user is a login name, not an address; or an OAuth2
// account without user) → clear load error instead of an unsendable account.
func TestValidate_EmptyFromWithoutAddressUserFails(t *testing.T) {
	for _, acc := range []AccountConfig{
		{Name: "Login", IMAP: "imap.example.com:993", SMTP: "smtp.example.com:587", User: "DOMAIN\\me"},
		{Name: "OAuth", IMAP: "imap.example.com:993", SMTP: "smtp.example.com:587", AuthType: "oauth2"},
	} {
		cfg := &Config{Accounts: []AccountConfig{acc}}
		err := cfg.validate()
		if err == nil {
			t.Errorf("%s: expected error for empty from with non-address user", acc.Name)
			continue
		}
		if !strings.Contains(err.Error(), "from is required") {
			t.Errorf("%s: error should mention 'from is required', got: %v", acc.Name, err)
		}
	}
}

// A non-empty from that is not a valid address (from = "xx") must fail at
// load — the send path's extractDomain applies the same RFC 5322 bar when
// building the Message-ID, so such an account can never send.
func TestValidate_FromFormat(t *testing.T) {
	valid := []string{
		"me@example.com",
		"Me <me@example.com>",
		"Simon Späti <me@sub.example.co.uk>",
		"  me@example.com  ",
	}
	invalid := []string{
		"xx",
		"Name <xx>",
		"xx@",
		"@example.com",
		"me@example.com, other@example.com", // From is a single address
	}
	mk := func(from string) *Config {
		return &Config{Accounts: []AccountConfig{{
			Name: "T", IMAP: "imap.example.com:993", SMTP: "smtp.example.com:587",
			User: "u@example.com", From: from,
		}}}
	}
	for _, from := range valid {
		cfg := mk(from)
		if err := cfg.validate(); err != nil {
			t.Errorf("from %q: unexpected error: %v", from, err)
		}
		if cfg.Accounts[0].From != from {
			t.Errorf("from %q: validate must not rewrite a valid from, got %q", from, cfg.Accounts[0].From)
		}
	}
	for _, from := range invalid {
		err := mk(from).validate()
		if err == nil {
			t.Errorf("from %q: expected validation error, got nil", from)
			continue
		}
		if !strings.Contains(err.Error(), "not a valid email address") {
			t.Errorf("from %q: error should mention 'not a valid email address', got: %v", from, err)
		}
	}
}

// A [[senders]] alias exists only to send as its From address — an empty one
// would put an empty entry in the pre-send ctrl+f cycle.
func TestValidate_SenderRequiresValidFrom(t *testing.T) {
	base := AccountConfig{Name: "Test", IMAP: "imap.example.com:993", SMTP: "smtp.example.com:587", User: "test@example.com", From: "test@example.com"}
	for _, tc := range []struct{ from, want string }{
		{"", "from is required"},
		{"xx", "not a valid email address"},
	} {
		cfg := &Config{Accounts: []AccountConfig{base}, Senders: []SenderConfig{{Name: "alias", Account: "Test", From: tc.from}}}
		err := cfg.validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("sender from %q: want error containing %q, got %v", tc.from, tc.want, err)
		}
	}
	cfg := &Config{Accounts: []AccountConfig{base}, Senders: []SenderConfig{{Name: "alias", Account: "Test", From: "Alias <alias@example.com>"}}}
	if err := cfg.validate(); err != nil {
		t.Errorf("valid sender from: unexpected error: %v", err)
	}
}

// Through Load: a config file without from starts (fallback), one with a
// malformed from is rejected before neomd starts — not after the first mail.
func TestLoad_FromValidation(t *testing.T) {
	write := func(t *testing.T, from string) string {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		body := `
[[accounts]]
name     = "Main"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
password = "x"
` + from
		if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		return cfgPath
	}
	cfg, err := Load(write(t, ""))
	if err != nil {
		t.Fatalf("Load without from: %v", err)
	}
	if got := cfg.Accounts[0].From; got != "me@example.com" {
		t.Errorf("From = %q, want fallback to user", got)
	}
	_, err = Load(write(t, `from = "xx"`))
	if err == nil || !strings.Contains(err.Error(), "not a valid email address") {
		t.Errorf("Load with from=xx: want validation error, got %v", err)
	}
}

func TestValidate_NegativeUIValues(t *testing.T) {
	cfg := &Config{
		Accounts: []AccountConfig{{
			Name: "Test",
			IMAP: "imap.example.com:993",
			SMTP: "smtp.example.com:587",
			User: "test@example.com",
		}},
		UI: UIConfig{InboxCount: -1},
	}
	err := cfg.validate()
	if err == nil {
		t.Error("expected error for negative inbox_count")
	}
}

func TestLoad_AIConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfgBody := `
[[accounts]]
name     = "Personal"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
password = "x"
from     = "Me <me@example.com>"

[ai]
command = "claude"
args = ["--print", "--cwd"]
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AI.Command != "claude" {
		t.Errorf("AI.Command = %q, want %q", cfg.AI.Command, "claude")
	}
	if len(cfg.AI.Args) != 2 || cfg.AI.Args[0] != "--print" || cfg.AI.Args[1] != "--cwd" {
		t.Errorf("AI.Args = %v, want [--print --cwd]", cfg.AI.Args)
	}
}

func TestLoad_AIConfigOmittedFallsBackToDefault(t *testing.T) {
	// When [ai] is absent, defaults() supplies "claude" so the i key works
	// out of the box. Users who want the binding disabled set command = "".
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfgBody := `
[[accounts]]
name     = "Personal"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
password = "x"
from     = "Me <me@example.com>"
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AI.Command != "claude" {
		t.Errorf("AI.Command = %q, want %q (default from defaults())", cfg.AI.Command, "claude")
	}
}

func TestLoad_AIConfigEmptyStringDisables(t *testing.T) {
	// Setting command = "" must remain empty (override default) so the
	// binding can be disabled deliberately.
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfgBody := `
[[accounts]]
name     = "Personal"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
password = "x"
from     = "Me <me@example.com>"

[ai]
command = ""
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AI.Command != "" {
		t.Errorf("AI.Command = %q, want empty (explicit disable)", cfg.AI.Command)
	}
}

func TestUseKeyring(t *testing.T) {
	tests := []struct {
		password string
		want     bool
	}{
		{"keyring", true},
		{"actual-password", false},
		{"", false},
		{"$ENV_VAR", false},
		{"keyring-like", false},
	}
	for _, tt := range tests {
		acc := AccountConfig{Password: tt.password}
		if got := acc.UseKeyring(); got != tt.want {
			t.Errorf("UseKeyring(%q) = %v, want %v", tt.password, got, tt.want)
		}
	}
}

func TestResolveKeyringPassword(t *testing.T) {
	// Use the in-memory mock provided by zalando/go-keyring so tests don't
	// touch the real OS keyring.
	zalandokeyring.MockInit()

	t.Run("resolved when entry exists", func(t *testing.T) {
		const acct = "TestAcctResolved"
		if err := keyring.SetPassword(acct, "real-secret"); err != nil {
			t.Fatalf("SetPassword: %v", err)
		}
		got := resolveKeyringPassword(acct, "keyring")
		if got != "real-secret" {
			t.Errorf("got %q, want resolved password", got)
		}
		_ = keyring.DeletePassword(acct)
	})

	t.Run("sentinel preserved when entry missing", func(t *testing.T) {
		got := resolveKeyringPassword("MissingAcct", "keyring")
		if got != "keyring" {
			t.Errorf("got %q, want sentinel preserved", got)
		}
	})

	t.Run("non-sentinel passthrough", func(t *testing.T) {
		got := resolveKeyringPassword("any", "literal-password")
		if got != "literal-password" {
			t.Errorf("got %q, want passthrough", got)
		}
	})

	t.Run("empty account name passthrough", func(t *testing.T) {
		// Anonymous accounts (empty Name) should not trigger a keyring lookup.
		got := resolveKeyringPassword("", "keyring")
		if got != "keyring" {
			t.Errorf("got %q, want passthrough for empty account", got)
		}
	})
}

// TestResolveKeyringClientSecret pins oauth2_client_secret = "keyring": resolved
// from "account/<name>/oauth2_client_secret"; sentinel preserved when the entry
// is missing so the downstream OAuth2 error is clear.
func TestResolveKeyringClientSecret(t *testing.T) {
	zalandokeyring.MockInit()

	t.Run("resolved when entry exists", func(t *testing.T) {
		const acct = "TestAcctOAuth"
		if err := keyring.SetClientSecret(acct, "the-client-secret"); err != nil {
			t.Fatalf("SetClientSecret: %v", err)
		}
		defer keyring.DeleteClientSecret(acct)
		if got := resolveKeyringClientSecret(acct, "keyring"); got != "the-client-secret" {
			t.Errorf("got %q, want resolved client secret", got)
		}
	})

	t.Run("sentinel preserved when entry missing", func(t *testing.T) {
		if got := resolveKeyringClientSecret("MissingAcct", "keyring"); got != "keyring" {
			t.Errorf("got %q, want sentinel preserved", got)
		}
	})

	t.Run("non-sentinel passthrough", func(t *testing.T) {
		if got := resolveKeyringClientSecret("any", "literal-secret"); got != "literal-secret" {
			t.Errorf("got %q, want passthrough", got)
		}
	})

	t.Run("empty account name passthrough", func(t *testing.T) {
		if got := resolveKeyringClientSecret("", "keyring"); got != "keyring" {
			t.Errorf("got %q, want passthrough for empty account", got)
		}
	})

	t.Run("password keyring entry is not reused as client secret", func(t *testing.T) {
		const acct = "TestAcctPwOnly"
		if err := keyring.SetPassword(acct, "imap-password"); err != nil {
			t.Fatalf("SetPassword: %v", err)
		}
		defer keyring.DeletePassword(acct)
		if got := resolveKeyringClientSecret(acct, "keyring"); got != "keyring" {
			t.Errorf("got %q, want sentinel — separate keyring key per secret", got)
		}
	})
}

// TestLoad_KeyringResolvesClientSecret runs the sentinel through Load so the
// OAuth2 flow (which reads cfg.Accounts[i].OAuth2ClientSecret) sees the real
// value. A plain password account in the same file must be untouched.
func TestLoad_KeyringResolvesClientSecret(t *testing.T) {
	zalandokeyring.MockInit()
	const acctName = "GMail"
	const realSecret = "the-real-client-secret"
	if err := keyring.SetClientSecret(acctName, realSecret); err != nil {
		t.Fatalf("SetClientSecret: %v", err)
	}
	defer keyring.DeleteClientSecret(acctName)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgBody := `
[[accounts]]
name                 = "GMail"
auth_type            = "oauth2"
imap                 = "imap.gmail.com:993"
smtp                 = "smtp.gmail.com:587"
user                 = "me@gmail.com"
from                 = "Me <me@gmail.com>"
oauth2_client_id     = "client-id.apps.googleusercontent.com"
oauth2_client_secret = "keyring"
oauth2_issuer_url    = "https://accounts.google.com"

[[accounts]]
name     = "Plain"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
from     = "me@example.com"
password = "literal"
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(cfg.Accounts))
	}
	if got := cfg.Accounts[0].OAuth2ClientSecret; got != realSecret {
		t.Errorf("Accounts[0].OAuth2ClientSecret = %q, want resolved %q", got, realSecret)
	}
	if got := cfg.Accounts[1].Password; got != "literal" {
		t.Errorf("Accounts[1].Password = %q, want untouched literal", got)
	}
	if got := cfg.Accounts[1].OAuth2ClientSecret; got != "" {
		t.Errorf("Accounts[1].OAuth2ClientSecret = %q, want empty", got)
	}
}

// TestLoad_KeyringResolvesAcrossSenders verifies the senders-gap fix:
// PR #5 resolved keyring at IMAP construction time, leaving SMTP send paths
// reading the literal "keyring" sentinel. By moving resolution into Load(),
// every consumer (IMAP, SMTP, [[senders]] aliases) sees the resolved value.
func TestLoad_KeyringResolvesAcrossSenders(t *testing.T) {
	zalandokeyring.MockInit()
	const acctName = "Personal"
	const realPw = "the-real-password"
	if err := keyring.SetPassword(acctName, realPw); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	defer keyring.DeletePassword(acctName)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfgBody := `
[[accounts]]
name     = "Personal"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
password = "keyring"
from     = "Me <me@example.com>"

[[senders]]
name    = "Alias"
from    = "Alias <alias@example.com>"
account = "Personal"
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(cfg.Accounts))
	}
	if got := cfg.Accounts[0].Password; got != realPw {
		t.Errorf("Accounts[0].Password = %q, want resolved %q (the senders-gap fix)", got, realPw)
	}
	if cfg.Accounts[0].UseKeyring() {
		t.Error("UseKeyring() should be false after successful resolution")
	}
}

func TestLoad_AIConfigDefaultUsesInteractiveClaude(t *testing.T) {
	// Regression for two prior bugs:
	//   1. Defaults must NOT include `-p` (claude's print mode bills against
	//      API credits even with a Pro/Max subscription — triggered "Credit
	//      balance is too low" in real use).
	//   2. The arg string must mention {file} so claude knows which file to
	//      edit. Without it the spawn was `claude "fix grammar" /path/file`
	//      — claude treated the path positional as ignored text and started
	//      running `git status` in its cwd instead of editing the draft.
	//
	// Default `args = ["edit {file}: {prompt}"]` paired with cmd.Dir set to
	// the temp dir lets claude reach the file via its built-in Edit tool.
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfgBody := `
[[accounts]]
name     = "Personal"
imap     = "imap.example.com:993"
smtp     = "smtp.example.com:587"
user     = "me@example.com"
password = "x"
from     = "Me <me@example.com>"
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.AI.Args) != 1 {
		t.Fatalf("AI.Args = %v, want exactly one arg", cfg.AI.Args)
	}
	got := cfg.AI.Args[0]
	if !strings.Contains(got, "{file}") {
		t.Errorf("AI.Args = %q — must contain {file} placeholder so claude can locate the draft", got)
	}
	if !strings.Contains(got, "{prompt}") {
		t.Errorf("AI.Args = %q — must contain {prompt} placeholder so the typed instruction is forwarded", got)
	}
	for _, a := range cfg.AI.Args {
		if a == "-p" || a == "--print" {
			t.Errorf("default args contain %q — that forces API billing instead of subscription auth", a)
		}
	}
}

func TestLoad_SetsMergesFileNextToConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "neomd", "config.toml")
	// Load creates a placeholder config and returns a "please fill in" error;
	// we only need the side effect of a parsable file, so write a minimal valid one.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	minimal := "[[accounts]]\nname = \"t\"\nimap_host = \"imap.example.com:993\"\nsmtp_host = \"smtp.example.com:465\"\nuser = \"u@example.com\"\npassword = \"pw\"\nfrom = \"u@example.com\"\n"
	if err := os.WriteFile(path, []byte(minimal), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := filepath.Join(dir, "neomd", "merges.toml")
	if cfg.MergesFile != want {
		t.Errorf("MergesFile = %q, want %q", cfg.MergesFile, want)
	}
}

func TestIMAPTracePath_NextToMovesLog(t *testing.T) {
	if filepath.Dir(IMAPTracePath()) != filepath.Dir(AuditLogPath()) {
		t.Errorf("IMAPTracePath() = %q, want same dir as AuditLogPath() %q", IMAPTracePath(), AuditLogPath())
	}
	if filepath.Base(IMAPTracePath()) != "imap-trace.log" {
		t.Errorf("basename = %q, want imap-trace.log", filepath.Base(IMAPTracePath()))
	}
}

func TestUIConfig_InstantSwitchDefaultsTrue(t *testing.T) {
	var u UIConfig
	if !u.InstantSwitch() {
		t.Error("default must be true")
	}
	f := false
	u.InstantFolderSwitch = &f
	if u.InstantSwitch() {
		t.Error("explicit false must disable")
	}
}

func TestLoad_SetsTagsDirNextToConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "neomd", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	minimal := "[[accounts]]\nname = \"t\"\nimap_host = \"imap.example.com:993\"\nsmtp_host = \"smtp.example.com:465\"\nuser = \"u@example.com\"\npassword = \"pw\"\nfrom = \"u@example.com\"\n"
	if err := os.WriteFile(path, []byte(minimal), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := filepath.Join(dir, "neomd", "tags")
	if cfg.TagsDir != want {
		t.Errorf("TagsDir = %q, want %q", cfg.TagsDir, want)
	}
	// A config without [tags] has tagging on (default), plain chips (nerd_pill
	// off — it needs a nerd font) and the default key.
	if !cfg.Tags.Enabled {
		t.Error("absent [tags] section must leave tagging enabled (default on)")
	}
	if cfg.Tags.NerdPill {
		t.Error("absent [tags] section must default to nerd_pill = false (needs a nerd font)")
	}
	if cfg.Tags.TagsKey() != "t" {
		t.Errorf("TagsKey = %q, want t", cfg.Tags.TagsKey())
	}
}

func TestTagsConfig_EnabledOptIn(t *testing.T) {
	if (TagsConfig{}).Enabled {
		t.Error("zero-value TagsConfig (no defaults applied) must be disabled")
	}
	tc := TagsConfig{Enabled: true, Key: "t"}
	if !tc.Enabled {
		t.Error("explicit enabled=true must enable")
	}
	if tc.TagsKey() != "t" {
		t.Errorf("TagsKey = %q, want t", tc.TagsKey())
	}
	if (TagsConfig{}).TagsKey() != "t" {
		t.Error("zero-value TagsConfig must default to key k")
	}
}

func TestLoad_ParsesPerTagRules(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	conf := `[[accounts]]
name = "t"
imap_host = "imap.example.com:993"
smtp_host = "smtp.example.com:465"
user = "u@example.com"
password = "pw"
from = "u@example.com"

[tags]
enabled = true
key = "k"

[tags.important]
enabled = true
display = " Important"
fg = "#FFFF00"
bg = "#8B0000"

[tags.secret]
enabled = false

[tags.plain]
display = "Just Text"
`
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Tags.Enabled || cfg.Tags.TagsKey() != "k" {
		t.Errorf("[tags] scalars misparsed: %+v", cfg.Tags)
	}
	r, ok := cfg.Tags.Rule("important")
	if !ok {
		t.Fatal("[tags.important] not extracted")
	}
	if !r.Shown() || r.Display != " Important" || r.FG != "#FFFF00" || r.BG != "#8B0000" {
		t.Errorf("important rule = %+v", r)
	}
	// Case-insensitive lookup (IMAP keywords compare case-insensitively).
	if r, ok := cfg.Tags.Rule("IMPORTANT"); !ok || !r.Shown() {
		t.Errorf("Rule(IMPORTANT) = %+v,%v", r, ok)
	}
	r, ok = cfg.Tags.Rule("secret")
	if !ok || r.Shown() {
		t.Errorf("secret rule = %+v,%v — enabled=false must hide", r, ok)
	}
	// A rule without the enabled key defaults to shown.
	if r, ok = cfg.Tags.Rule("plain"); !ok || !r.Shown() || r.Display != "Just Text" {
		t.Errorf("plain rule = %+v,%v", r, ok)
	}
}

func TestTagsConfig_NerdPill(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	conf := `[[accounts]]
name = "t"
imap_host = "imap.example.com:993"
smtp_host = "smtp.example.com:465"
user = "u@example.com"
password = "pw"
from = "u@example.com"

[tags]
enabled = true
nerd_pill = true
mono = true
`
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tags.NerdPill {
		t.Error("nerd_pill = true must parse")
	}
	if !cfg.Tags.Mono {
		t.Error("mono = true must parse")
	}
	if (TagsConfig{}).NerdPill {
		t.Error("nerd_pill must default to false (padded-text fallback)")
	}
}

func TestNotesConfig_Defaults(t *testing.T) {
	cfg := defaults()
	if !cfg.Notes.Enabled || cfg.Notes.NotesFolder() != "neomd/Notes" {
		t.Errorf("defaults: enabled=%v folder=%q", cfg.Notes.Enabled, cfg.Notes.NotesFolder())
	}
	if (NotesConfig{}).NotesFolder() != "neomd/Notes" {
		t.Error("zero-value NotesConfig must fall back to neomd/Notes")
	}
	if (NotesConfig{Folder: " Notes "}).NotesFolder() != "Notes" {
		t.Error("configured folder must be trimmed and used")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	conf := `[[accounts]]
name = "t"
imap_host = "imap.example.com:993"
smtp_host = "smtp.example.com:465"
user = "u@example.com"
password = "pw"
from = "u@example.com"

[notes]
enabled = false
folder = "Notes"
`
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Notes.Enabled || loaded.Notes.NotesFolder() != "Notes" {
		t.Errorf("[notes] not parsed: %+v", loaded.Notes)
	}
	if loaded.NotesDir != filepath.Join(dir, "notes") {
		t.Errorf("NotesDir = %q", loaded.NotesDir)
	}
}

func TestLoad_AlternativeEmails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := `
alternative_emails = ["*@example.net"]

[[accounts]]
name = "Work"
imap = "imap.example.com:993"
smtp = "smtp.example.com:587"
user = "me@example.com"
password = "x"
from = "Me <me@example.com>"
alternative_emails = ["inquiries@example.com", "*@example.org"]
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Accounts[0].AlternativeEmails
	if len(got) != 2 || got[0] != "inquiries@example.com" || got[1] != "*@example.org" {
		t.Fatalf("account alternative_emails = %v, want [inquiries@example.com *@example.org]", got)
	}
	if !cfg.Accounts[0].MatchesAlternative("Inquiries@Example.com") {
		t.Error("exact entry should match case-insensitively")
	}
	if !cfg.Accounts[0].MatchesAlternative("anything@example.org") {
		t.Error("*@example.org should match anything@example.org")
	}
	if cfg.Accounts[0].MatchesAlternative("me@example.com") {
		t.Error("the account From itself is not an alternative")
	}
	if cfg.Accounts[0].MatchesAlternative("x@notexample.org") {
		t.Error("wildcard must match the whole domain, not a suffix")
	}
	if !cfg.MatchesAlternative("hello@example.net") {
		t.Error("root-level *@example.net should match hello@example.net")
	}
	if cfg.MatchesAlternative("hello@example.org") {
		t.Error("root-level list must not include account-level entries")
	}
}

func TestValidateSendKey(t *testing.T) {
	valid := []struct {
		raw  string
		want string
	}{
		{"", "enter"},
		{"enter", "enter"},
		{"ENTER", "enter"},
		{"return", "enter"},
		{"alt+enter", "alt+enter"},
		{"Alt+Enter", "alt+enter"},
		{"S", "S"},
		{"y", "y"},
		{"ctrl+s", "ctrl+s"},
		{"Ctrl+S", "ctrl+s"},
		{"f5", "f5"},
		{"F12", "f12"},
	}
	for _, tt := range valid {
		if err := validateSendKey(tt.raw); err != nil {
			t.Errorf("validateSendKey(%q) unexpected error: %v", tt.raw, err)
		}
		if got := (UIConfig{SendKey: tt.raw}).SendKeyOrDefault(); got != tt.want {
			t.Errorf("SendKeyOrDefault(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}

	invalid := []struct {
		raw     string
		wantSub string
	}{
		{"ctrl+enter", "Bubble Tea v1"},
		{"Ctrl+Enter", "alt+enter"},
		{"e", "conflicts"},
		{"s", "conflicts"},
		{"ctrl+f", "conflicts"},
		{"ctrl+b", "conflicts"},
		{"d", "conflicts"},
		{"l", "conflicts"},
		{"esc", "conflicts"},
		{"ctrl+m", "aliases"},
		{"ctrl+shift+enter", "not a valid key"},
		{"nonsense", "not a valid key"},
	}
	for _, tt := range invalid {
		err := validateSendKey(tt.raw)
		if err == nil {
			t.Errorf("validateSendKey(%q) expected error, got nil", tt.raw)
			continue
		}
		if !strings.Contains(err.Error(), tt.wantSub) {
			t.Errorf("validateSendKey(%q) error = %q, want substring %q", tt.raw, err.Error(), tt.wantSub)
		}
	}
}

func TestLoad_SendKey(t *testing.T) {
	base := `
[[accounts]]
name = "Personal"
imap = "imap.example.com:993"
smtp = "smtp.example.com:587"
user = "me@example.com"
password = "x"
from = "Me <me@example.com>"
`
	t.Run("alt+enter accepted", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(base+"\n[ui]\nsend_key = \"Alt+Enter\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if got := cfg.UI.SendKeyOrDefault(); got != "alt+enter" {
			t.Errorf("SendKeyOrDefault() = %q, want %q", got, "alt+enter")
		}
	})

	t.Run("ctrl+enter rejected at load", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(base+"\n[ui]\nsend_key = \"ctrl+enter\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "alt+enter") {
			t.Errorf("Load(ctrl+enter) err = %v, want helpful alt+enter error", err)
		}
	})
}

func TestWriteDefault_NoLegacyAccountTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := writeDefault(path, defaults()); err != nil {
		t.Fatalf("writeDefault() error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read error: %v", err)
	}
	text := string(data)
	for _, bad := range []string{"[account]", "[account."} {
		if strings.Contains(text, bad) {
			t.Errorf("default config contains legacy %q table:\n%s", bad, text)
		}
	}
	if !strings.Contains(text, "[[accounts]]") {
		t.Errorf("default config is missing [[accounts]]:\n%s", text)
	}
}

func TestWriteDefault_RoundTripsThroughLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := writeDefault(path, defaults()); err != nil {
		t.Fatalf("writeDefault() error: %v", err)
	}
	var got Config
	if _, err := toml.DecodeFile(path, &got); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if len(got.Accounts) != 1 || got.Accounts[0].Name != "Personal" {
		t.Errorf("Accounts = %+v, want one account named Personal", got.Accounts)
	}
	if got.Account != nil {
		t.Errorf("legacy Account = %+v, want nil", got.Account)
	}
}

func TestActiveAccounts_LegacyAccountBlock(t *testing.T) {
	var cfg Config
	content := "[account]\nname = \"Old\"\nuser = \"me@example.com\"\n"
	if _, err := toml.Decode(content, &cfg); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	got := cfg.ActiveAccounts()
	if len(got) != 1 || got[0].Name != "Old" || got[0].User != "me@example.com" {
		t.Errorf("ActiveAccounts() = %+v, want the legacy account", got)
	}
}

func TestActiveAccounts_NilLegacyAccount(t *testing.T) {
	if got := (&Config{}).ActiveAccounts(); got != nil {
		t.Errorf("ActiveAccounts() = %+v, want nil", got)
	}
}
