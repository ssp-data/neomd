package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/sspaeti/neomd/internal/config"
	"github.com/sspaeti/neomd/internal/editor"
	"github.com/sspaeti/neomd/internal/imap"
)

func TestValidateAddressField(t *testing.T) {
	valid := []struct {
		name     string
		value    string
		required bool
	}{
		{"bare", "alice@example.com", true},
		{"display name with umlauts", "Simon Späti <simon@ssp.sh>", true},
		{"unquoted dot in display name", "Dr. Hans Müller <h.mueller@uni-zh.ch>", true},
		{"quoted comma in display name", `"Späti, Simon" <simon@ssp.sh>, bob@example.com`, true},
		{"multiple addresses", "a@x.io, Bob <b@x.io>, c@y.org", true},
		{"trailing comma ignored", "a@x.io, ", true},
		{"empty optional cc", "", false},
	}
	for _, tt := range valid {
		if err := validateAddressField("To", tt.value, tt.required); err != "" {
			t.Errorf("%s: validateAddressField(%q) = %q, want empty", tt.name, tt.value, err)
		}
	}

	invalid := []struct {
		name     string
		value    string
		required bool
	}{
		{"empty required to", "", true},
		{"whitespace required to", "   ", true},
		{"only comma", ",", true},
		{"plain words no at", "some email", true},
		{"missing domain dot", "alice@gmail", true},
		{"missing local part", "@example.com", true},
		{"missing domain", "alice@", true},
		{"missing comma between two addresses", "a@b.com c@d.com", true},
		{"unclosed angle bracket", "Bob <bob@example.com", true},
		{"trailing text after angle bracket", "Bob <bob@example.com> extra", true},
		{"unclosed quote", `"Späti, Simon <simon@ssp.sh>`, true},
		{"double dot in domain", "alice@example..com", true},
		{"second entry invalid", "alice@example.com, notanemail", false},
		{"control char", "alice@example.com\r\nBcc: evil@x.com", true},
	}
	for _, tt := range invalid {
		if err := validateAddressField("To", tt.value, tt.required); err == "" {
			t.Errorf("%s: validateAddressField(%q) unexpectedly accepted", tt.name, tt.value)
		}
	}
}

func TestPresendValidation_BlocksSendAndPreservesDraftForReEdit(t *testing.T) {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{
			{Name: "Personal", User: "simon@ssp.sh", From: "Simon Späti <simon@ssp.sh>", SMTP: "127.0.0.1:1"},
			{Name: "Work", User: "work@company.example", From: "Work <work@company.example>", SMTP: "127.0.0.1:1"},
		},
		Folders: config.FoldersConfig{Sent: "Sent"},
	}

	t.Run("malformed header blocks send and round-trips back into editor prelude", func(t *testing.T) {
		m := Model{
			cfg:            cfg,
			accounts:       cfg.ActiveAccounts(),
			openEmail:      &imap.Email{UID: 7, Folder: "INBOX", MessageID: "<m1@x.com>"},
			pendingIsReply: true,
			width:          100,
		}
		raw := "# [neomd: from: Simon Späti <simon@ssp.sh>]\n" +
			"# [neomd: to: alice@example.com]\n" +
			"# [neomd: ccc: bob@example.com]\n" +
			"# [neomd: subject: Re: Hello]\n\n" +
			"Important email body that must not be lost.\n"

		mm, _ := m.Update(parseEditorDone(raw, false, "", "", "", "", ""))
		m = mm.(Model)
		if m.state != statePresend {
			t.Fatalf("state = %v, want statePresend", m.state)
		}
		if !m.isError || !strings.Contains(m.status, "Cannot send") {
			t.Errorf("expected red error status, got isError=%v status=%q", m.isError, m.status)
		}
		view := m.viewPresend()
		if !strings.Contains(view, "Invalid header") || !strings.Contains(view, "ccc") {
			t.Errorf("pre-send view should highlight malformed header:\n%s", view)
		}

		// Pressing enter (send) must be blocked — stays on pre-send, draft intact.
		mm, cmd := m.Update(pressEnter())
		m = mm.(Model)
		if cmd != nil || m.state != statePresend || m.pendingSend == nil {
			t.Fatalf("send must be blocked on invalid header: state=%v cmd=%v pendingSend=%v", m.state, cmd, m.pendingSend)
		}

		// Pressing l (send-later) must also be blocked.
		mm, cmd = m.Update(key("l"))
		m = mm.(Model)
		if cmd != nil || m.sendLaterActive || m.state != statePresend {
			t.Fatalf("send-later must be blocked on invalid header: active=%v state=%v", m.sendLaterActive, m.state)
		}

		// Re-opening editor prelude must preserve the exact typo line and full body.
		reopenPrelude := m.presendPrelude(m.pendingSend)
		if !strings.Contains(reopenPrelude, "# [neomd: ccc: bob@example.com]\n") {
			t.Errorf("re-edit prelude lost malformed header line:\n%s", reopenPrelude)
		}
		if !strings.Contains(m.pendingSend.body, "Important email body that must not be lost.") {
			t.Errorf("body lost: %q", m.pendingSend.body)
		}
		if strings.Contains(m.pendingSend.body, "ccc:") {
			t.Errorf("malformed header leaked into body: %q", m.pendingSend.body)
		}
		if !m.pendingIsReply || m.pendingSend.replyToUID != 7 {
			t.Errorf("reply tracking lost across validation error")
		}

		// Fixing ccc -> cc clears the error and allows sending.
		fixed := strings.Replace(reopenPrelude+m.pendingSend.body, "# [neomd: ccc: bob@example.com]", "# [neomd: cc: bob@example.com]", 1)
		mm, _ = m.Update(parseEditorDone(fixed, false, "", "", "", "", ""))
		m = mm.(Model)
		if m.isError || m.validatePendingSend(m.pendingSend).HasErrors() {
			t.Fatalf("fixed draft still has errors: status=%q val=%+v", m.status, m.validatePendingSend(m.pendingSend))
		}
		if m.pendingSend.cc != "bob@example.com" {
			t.Errorf("fixed Cc = %q, want bob@example.com", m.pendingSend.cc)
		}
	})

	t.Run("invalid To address blocks send", func(t *testing.T) {
		m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100}
		raw := "# [neomd: to: some email]\n# [neomd: subject: Hi]\n\nBody text\n"
		mm, _ := m.Update(parseEditorDone(raw, false, "", "", "", "", ""))
		m = mm.(Model)
		if !m.validatePendingSend(m.pendingSend).HasErrors() {
			t.Fatal("expected To validation error for 'some email'")
		}
		mm, cmd := m.Update(pressEnter())
		m = mm.(Model)
		if cmd != nil || m.state != statePresend {
			t.Fatalf("send must be blocked for invalid To: state=%v cmd=%v", m.state, cmd)
		}
		if !strings.Contains(m.viewPresend(), "some email") {
			t.Errorf("pre-send view should show invalid To value:\n%s", m.viewPresend())
		}
	})

	t.Run("unknown edited From blocks send and ctrl+f recovers", func(t *testing.T) {
		m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100}
		raw := "# [neomd: from: typo@wrong.example]\n# [neomd: to: alice@example.com]\n# [neomd: subject: Hi]\n\nBody\n"
		mm, _ := m.Update(parseEditorDone(raw, false, "", "", "", "", ""))
		m = mm.(Model)
		if m.pendingSend.invalidFrom != "typo@wrong.example" {
			t.Fatalf("invalidFrom = %q, want typo@wrong.example", m.pendingSend.invalidFrom)
		}
		mm, cmd := m.Update(pressEnter())
		m = mm.(Model)
		if cmd != nil || m.state != statePresend {
			t.Fatal("send must be blocked when edited From is unrecognized")
		}
		// Re-edit prelude keeps the typed From so user can fix the typo.
		if !strings.Contains(m.presendPrelude(m.pendingSend), "# [neomd: from: typo@wrong.example]") {
			t.Errorf("re-edit prelude lost invalid From:\n%s", m.presendPrelude(m.pendingSend))
		}
		// Or cycling with ctrl+f recovers cleanly to a configured From.
		mm, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlF})
		m = mm.(Model)
		if m.pendingSend.invalidFrom != "" || m.validatePendingSend(m.pendingSend).HasErrors() {
			t.Errorf("ctrl+f should clear invalidFrom error, got %+v", m.validatePendingSend(m.pendingSend))
		}
	})
}

func TestEditorHeaderEdits_DeleteCCAndAutoBCC(t *testing.T) {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{
			{Name: "Personal", User: "simon@ssp.sh", From: "Simon Späti <simon@ssp.sh>"},
		},
		AutoBCC: "simon.spaeti@gmail.com",
		Folders: config.FoldersConfig{Sent: "Sent"},
	}
	m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100}

	// Simulate user deleting both the cc and bcc (auto_bcc) lines in Neovim.
	raw := "# [neomd: from: Simon Späti <simon@ssp.sh>]\n" +
		"# [neomd: to: alice@example.com]\n" +
		"# [neomd: subject: Re: Neue Mieterin in den Büros]\n\n" +
		"Hello Alice\n"
	mm, _ := m.Update(parseEditorDone(raw, false, "alice@example.com", "old-cc@example.com", "simon.spaeti@gmail.com", "Simon Späti <simon@ssp.sh>", "Re: Neue Mieterin in den Büros"))
	m = mm.(Model)
	if m.pendingSend == nil {
		t.Fatal("expected pendingSend")
	}
	if m.pendingSend.cc != "" {
		t.Errorf("deleted cc was restored to %q", m.pendingSend.cc)
	}
	if m.pendingSend.bcc != "" {
		t.Errorf("deleted bcc/auto_bcc was restored to %q", m.pendingSend.bcc)
	}
}

func TestAIHandoff_FallbackWhenHeadersStripped(t *testing.T) {
	// If an AI tool strips every `# [neomd: ...]` line, keep previous headers.
	msg := parseEditorDone("Polished body text.\n", true, "a@x.com", "c@x.com", "b@x.com", "me@x.com", "Hi")
	if msg.to != "a@x.com" || msg.cc != "c@x.com" || msg.bcc != "b@x.com" || msg.subject != "Hi" {
		t.Errorf("AI handoff without headers lost fallback: %+v", msg)
	}
	// If headers ARE present (e.g. AI deleted cc line), respect the edit.
	withHeaders := "# [neomd: to: a@x.com]\n# [neomd: subject: Hi]\n\nPolished body text.\n"
	msg2 := parseEditorDone(withHeaders, true, "a@x.com", "c@x.com", "b@x.com", "me@x.com", "Hi")
	if msg2.cc != "" || msg2.bcc != "" {
		t.Errorf("AI handoff with headers should honor deleted cc/bcc, got %+v", msg2)
	}
}

func TestPresend_ConfigurableSendKey(t *testing.T) {
	addr, rec := startFakeSMTP(t)
	cfg := &config.Config{
		Accounts: []config.AccountConfig{
			{Name: "Personal", User: "simon@ssp.sh", Password: "pw", From: "Simon Späti <simon@ssp.sh>", SMTP: addr},
		},
		UI:      config.UIConfig{SendKey: "alt+enter"},
		Folders: config.FoldersConfig{Sent: "Sent"},
	}
	m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100}
	content := editor.Prelude("alice@example.com", "", "", "Simon Späti <simon@ssp.sh>", "Safe send", "") + "Hello!\n"
	mm, _ := m.Update(parseEditorDone(content, false, "", "", "", "", ""))
	m = mm.(Model)
	if m.state != statePresend {
		t.Fatalf("state = %v, want statePresend", m.state)
	}

	// Footer hint must reflect alt+enter, not enter.
	view := m.viewPresend()
	if !strings.Contains(view, "alt+enter send") {
		t.Errorf("viewPresend footer should advertise configured send_key:\n%s", view)
	}

	// Plain Enter must NOT send!
	mm, cmd := m.Update(pressEnter())
	m = mm.(Model)
	if cmd != nil || m.state != statePresend || m.pendingSend == nil {
		t.Fatalf("plain Enter sent email when send_key=alt+enter: state=%v cmd=%v", m.state, cmd)
	}

	// Alt+Enter MUST send!
	mm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	m = mm.(Model)
	findSendDone(t, runCmds(t, cmd))
	_, _, rcpt, _ := rec.snapshot()
	if len(rcpt) != 1 || rcpt[0] != "alice@example.com" {
		t.Errorf("RCPT = %v, want [alice@example.com]", rcpt)
	}
}

func TestPresendValidation_MisplacedBccBelowBodyAndAIHandoffIntro(t *testing.T) {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{
			{Name: "Personal", User: "simon@ssp.sh", From: "Simon Späti <simon@ssp.sh>", SMTP: "127.0.0.1:1"},
		},
		Folders: config.FoldersConfig{Sent: "Sent", Drafts: "Drafts"},
	}

	t.Run("bcc header below body blocks send, send-later, and draft save without leaking", func(t *testing.T) {
		m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100}
		raw := "# [neomd: to: alice@example.com]\n# [neomd: subject: Hi]\n\nHello Alice,\n\n# [neomd: bcc: secret@example.com]\n"
		mm, _ := m.Update(parseEditorDone(raw, false, "", "", "", "", ""))
		m = mm.(Model)
		if m.state != statePresend || !m.isError {
			t.Fatalf("expected error on pre-send: state=%v isError=%v status=%q", m.state, m.isError, m.status)
		}
		if strings.Contains(m.pendingSend.body, "secret@example.com") {
			t.Fatalf("misplaced bcc leaked into body: %q", m.pendingSend.body)
		}
		// Send blocked.
		mm, cmd := m.Update(pressEnter())
		m = mm.(Model)
		if cmd != nil || m.state != statePresend {
			t.Fatal("send must be blocked when header is placed below body")
		}
		// Draft save (`d`) blocked while malformed/misplaced header lines exist so nothing is lost.
		mm, cmd = m.Update(key("d"))
		m = mm.(Model)
		if cmd != nil || m.state != statePresend || !strings.Contains(m.status, "Cannot save draft") {
			t.Fatalf("draft save should block with malformed header line: cmd=%v status=%q", cmd, m.status)
		}
		// Re-edit prelude moves the line into the top header block so user can fix/keep it.
		if !strings.Contains(m.presendPrelude(m.pendingSend), "# [neomd: bcc: secret@example.com]\n") {
			t.Errorf("re-edit prelude lost misplaced bcc line:\n%s", m.presendPrelude(m.pendingSend))
		}
	})

	t.Run("AI handoff intro line above headers blocks send instead of leaking headers into body", func(t *testing.T) {
		m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100}
		aiOut := "Here is the polished email:\n\n" +
			"# [neomd: from: Simon Späti <simon@ssp.sh>]\n" +
			"# [neomd: to: alice@example.com]\n" +
			"# [neomd: bcc: secret@example.com]\n" +
			"# [neomd: subject: Hi]\n\n" +
			"Polished body.\n"
		msg := parseEditorDone(aiOut, true, "alice@example.com", "", "secret@example.com", "Simon Späti <simon@ssp.sh>", "Hi")
		if len(msg.invalidHeaders) == 0 {
			t.Fatal("AI intro line above headers must flag misplaced headers instead of silently falling back")
		}
		mm, _ := m.Update(msg)
		m = mm.(Model)
		if strings.Contains(m.pendingSend.body, "[neomd:") {
			t.Errorf("headers leaked into body after AI intro line:\n%s", m.pendingSend.body)
		}
		mm, cmd := m.Update(pressEnter())
		m = mm.(Model)
		if cmd != nil || m.state != statePresend {
			t.Fatal("send must be blocked after AI placed intro line above headers")
		}
	})
}

func TestNeovimViewHeader_IncludesCCAndBCC(t *testing.T) {
	date := time.Date(2026, time.December, 21, 16, 25, 9, 0, time.FixedZone("CET", 3600))
	withAll := &imap.Email{
		From:    "Simon Späti <simon@ssp.sh>",
		To:      "Neomd Demo <neomd.demo@ssp.sh>",
		CC:      "cc@example.com",
		BCC:     "bcc@example.com",
		Subject: "Test",
		Date:    date,
	}
	got := neovimViewHeader(withAll)
	for _, want := range []string{
		"From:    Simon Späti <simon@ssp.sh>\n",
		"To:      Neomd Demo <neomd.demo@ssp.sh>\n",
		"Cc:      cc@example.com\n",
		"Bcc:     bcc@example.com\n",
		"Subject: Test\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("neovimViewHeader missing %q:\n%s", want, got)
		}
	}

	withoutOptional := &imap.Email{
		From:    "a@x.com",
		To:      "b@x.com",
		Subject: "Test",
		Date:    date,
	}
	gotMin := neovimViewHeader(withoutOptional)
	if strings.Contains(gotMin, "Cc:") || strings.Contains(gotMin, "Bcc:") {
		t.Errorf("empty Cc/Bcc should be omitted:\n%s", gotMin)
	}
}

// When SMTP fails (e.g. 550 rejected recipient like noemailexists@example.com),
// neomd must NOT jump to Inbox and drop pendingSend: the user stays on pre-send
// with the red error banner and their full draft, attachments, and reply
// tracking intact so they can press `e` to fix and resend. On success, state
// moves to Inbox and the Sent folder cache is invalidated.
func TestPresend_SMTPFailureStaysOnPresendAndPreservesDraft(t *testing.T) {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{
			{Name: "Personal", User: "neomd.demo@ssp.sh", From: "Neomd Demo <neomd.demo@ssp.sh>", SMTP: "127.0.0.1:1"},
		},
		Folders: config.FoldersConfig{Sent: "Sent"},
	}
	m := Model{
		cfg:            cfg,
		accounts:       cfg.ActiveAccounts(),
		inbox:          newInboxList(100, 20, "Sent", "Drafts"),
		openEmail:      &imap.Email{UID: 11, Folder: "INBOX", MessageID: "<m11@x.com>"},
		pendingIsReply: true,
		attachments:    []string{"/tmp/report.pdf"},
		folderCache: map[string]folderSnapshot{
			cacheKey("Personal", "Sent"): {emails: []imap.Email{{UID: 1, Subject: "Old"}}},
		},
		width: 100,
	}
	raw := "# [neomd: from: Neomd Demo <neomd.demo@ssp.sh>]\n" +
		"# [neomd: to: simon@sspaeti.com]\n" +
		"# [neomd: cc: noemailexists@example.com]\n" +
		"# [neomd: bcc: simon@sspaeti.com]\n" +
		"# [neomd: subject: testing this2]\n\n" +
		"does it work?\n"
	mm, _ := m.Update(parseEditorDone(raw, false, "", "", "", "", ""))
	m = mm.(Model)
	// Restore attachment after editorDoneMsg replaced from [attach] lines.
	m.attachments = []string{"/tmp/report.pdf"}

	// Press send: stays on statePresend with dedicated sending flag and intact draft.
	mm, cmd := m.Update(pressEnter())
	m = mm.(Model)
	if cmd == nil {
		t.Fatal("expected send command")
	}
	if m.state != statePresend || !m.sending {
		t.Fatalf("during send: state=%v sending=%v, want statePresend + sending", m.state, m.sending)
	}
	if m.pendingSend == nil || len(m.attachments) != 1 || !m.pendingIsReply {
		t.Fatalf("draft wiped prematurely while send in flight: ps=%v attach=%v reply=%v", m.pendingSend, m.attachments, m.pendingIsReply)
	}
	if !strings.Contains(m.viewPresend(), "Sending") {
		t.Errorf("pre-send view should show Sending spinner:\n%s", m.viewPresend())
	}

	// Background messages (errMsg, emailsLoadedMsg, autoScreenDoneMsg) clear
	// m.loading, NOT m.sending — pressing send again mid-flight must NOT fire a
	// second send command.
	mm, _ = m.Update(errMsg{err: errTest})
	m = mm.(Model)
	if !m.sending {
		t.Fatal("errMsg cleared m.sending mid-send")
	}
	mm, cmd2 := m.Update(pressEnter())
	m = mm.(Model)
	if cmd2 != nil {
		t.Fatal("second send command fired after background errMsg arrived mid-send")
	}

	// Simulate SMTP 550 rejection returning via sendDoneMsg.
	mm, _ = m.Update(sendDoneMsg{err: errTest})
	m = mm.(Model)
	if m.state != statePresend || m.sending {
		t.Fatalf("after SMTP error: state=%v sending=%v, want statePresend + not sending", m.state, m.sending)
	}
	if !m.isError || !strings.Contains(m.status, "Send failed") || !strings.Contains(m.status, errTest.Error()) {
		t.Errorf("expected red Send failed banner, got isError=%v status=%q", m.isError, m.status)
	}
	if m.pendingSend == nil || m.pendingSend.body != "does it work?" || len(m.attachments) != 1 || !m.pendingIsReply {
		t.Fatalf("draft/attachments/reply lost after SMTP error: ps=%+v attach=%v reply=%v", m.pendingSend, m.attachments, m.pendingIsReply)
	}

	// Stray keypress on pre-send must not wipe the red SMTP error, and the
	// view must render the action hints (e edit, d draft) on their own line
	// below the wrapped error so long SMTP messages never clip them.
	mm, _ = m.Update(key("j"))
	m = mm.(Model)
	if !m.isError || !strings.Contains(m.status, "Send failed") {
		t.Errorf("stray keypress cleared SMTP error: isError=%v status=%q", m.isError, m.status)
	}
	errView := m.viewPresend()
	if !strings.Contains(errView, "e edit") || !strings.Contains(errView, "d draft") {
		t.Errorf("pre-send error view must show e edit and d draft hints on a separate line:\n%s", errView)
	}
	// Verify long SMTP error with literal \n wraps cleanly onto multiple lines
	// with the action hints below it.
	m.status = `Send failed: SMTP RCPT TO noemailexists@example.com: 451 "Unroutable recipient address: noemailexists@example.com - Could not find\nany mailserver for recipient domain example.com."`
	wrappedView := m.viewPresend()
	if strings.Contains(wrappedView, `\n`) {
		t.Errorf("escaped \\n should be cleaned up before wrapping:\n%s", wrappedView)
	}
	lines := strings.Split(strings.TrimRight(wrappedView, "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "e edit") || !strings.Contains(last, "d draft") {
		t.Errorf("last line should hold action hints, got %q", last)
	}

	// Now simulate a successful retry: transitions to Inbox, clears draft, invalidates Sent cache.
	mm, _ = m.Update(sendDoneMsg{replyToUID: 11, replyToFolder: "INBOX"})
	m = mm.(Model)
	if m.state != stateInbox || m.pendingSend != nil || m.attachments != nil || m.pendingIsReply {
		t.Fatalf("after success: state=%v ps=%v attach=%v reply=%v", m.state, m.pendingSend, m.attachments, m.pendingIsReply)
	}
	if m.isError || m.status != "Sent!" {
		t.Errorf("expected Sent!, got isError=%v status=%q", m.isError, m.status)
	}
	if _, cached := m.folderCache[cacheKey("Personal", "Sent")]; cached {
		t.Error("Sent folder cache should be invalidated after successful send")
	}
}

// An emoji reaction finishing (success or failure) while the user has moved on
// to compose/pre-send a new email must never wipe pendingSend, clear attachments,
// clobber m.sending, or yank the user back to Inbox.
func TestPresend_ReactionFinishingDoesNotWipeOpenDraft(t *testing.T) {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{
			{Name: "Personal", User: "simon@ssp.sh", From: "Simon Späti <simon@ssp.sh>", SMTP: "127.0.0.1:1"},
		},
		Folders: config.FoldersConfig{Sent: "Sent"},
	}
	m := Model{
		cfg:         cfg,
		accounts:    cfg.ActiveAccounts(),
		inbox:       newInboxList(100, 20, "Sent", "Drafts"),
		state:       statePresend,
		attachments: []string{"/tmp/offer.pdf"},
		pendingSend: &pendingSendData{
			to:      "alice@example.com",
			subject: "New draft",
			body:    "Important draft body",
		},
		width: 100,
	}

	// Reaction succeeds while user is on pre-send.
	mm, _ := m.Update(sendDoneMsg{isReaction: true, replyToUID: 5, replyToFolder: "INBOX"})
	m = mm.(Model)
	if m.state != statePresend || m.pendingSend == nil || m.pendingSend.body != "Important draft body" || len(m.attachments) != 1 {
		t.Fatalf("reaction success clobbered open pre-send draft: state=%v ps=%+v attach=%v", m.state, m.pendingSend, m.attachments)
	}

	// Reaction fails while user is on pre-send: must not overwrite pre-send status/error.
	mm, _ = m.Update(sendDoneMsg{isReaction: true, err: errTest})
	m = mm.(Model)
	if m.state != statePresend || m.pendingSend == nil || m.status != "" || m.isError {
		t.Fatalf("reaction error leaked onto unrelated pre-send draft: state=%v status=%q isError=%v", m.state, m.status, m.isError)
	}
}

// TestPresend_SendingLabelSurvivesBackgroundStatus pins that the pre-send
// footer keeps saying "Scheduling…" while a send-later is in flight even
// when a background errMsg overwrites m.status mid-flight.
func TestPresend_SendingLabelSurvivesBackgroundStatus(t *testing.T) {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{{Name: "Personal", User: "simon@ssp.sh", From: "Simon Späti <simon@ssp.sh>"}},
		Folders:  config.FoldersConfig{Sent: "Sent"},
	}
	m := Model{cfg: cfg, accounts: cfg.ActiveAccounts(), width: 100, state: statePresend,
		pendingSend: &pendingSendData{to: "alice@example.com", subject: "Hi", body: "Hello"},
		sending:     true, sendingLabel: "Scheduling…", status: "Scheduling…"}
	mm, _ := m.Update(errMsg{err: errors.New("bg fetch failed")})
	m = mm.(Model)
	if view := m.viewPresend(); !strings.Contains(view, "Scheduling…") || strings.Contains(view, "Sending…") {
		t.Errorf("footer should keep showing Scheduling… during send-later:\n%s", view)
	}
}
