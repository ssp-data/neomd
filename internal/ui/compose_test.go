package ui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sspaeti/neomd/internal/contacts"
)

// Typing a person's NAME in To/Cc/Bcc must suggest their address as
// "Name <addr>" — the contacts store (harvested + [contacts] file) is a
// suggestion source, not just the bare screener-list addresses.
func TestComposeSuggestions_MatchContactName(t *testing.T) {
	s := contacts.Load(filepath.Join(t.TempDir(), "contacts"))
	s.HarvestField("Max Muster <max@muster.example>")

	c := newComposeModel()
	c.contacts = s
	c.knownAddrs = []string{"max@muster.example", "other@x.io"} // screener list: bare, no names
	c.step = stepTo

	for _, query := range []string{"max", "muster", "Max Mus", "muster.example"} {
		c.to.SetValue(query)
		c.updateSuggestions()
		want := "Max Muster <max@muster.example>"
		found := false
		for _, sug := range c.suggestions {
			if sug == want {
				found = true
			}
			if sug == "max@muster.example" {
				t.Errorf("query %q: bare duplicate of a named contact suggested: %v", query, c.suggestions)
			}
		}
		if !found {
			t.Errorf("query %q: want suggestion %q, got %v", query, want, c.suggestions)
		}
	}

	// Unknown-name screener addresses still suggested bare.
	c.to.SetValue("other")
	c.updateSuggestions()
	if len(c.suggestions) != 1 || c.suggestions[0] != "other@x.io" {
		t.Errorf("bare screener suggestion broken: %v", c.suggestions)
	}
}

// Nil contacts store (fresh install, empty cache) must not panic and must
// keep plain screener-list completion working.
func TestComposeSuggestions_NilStoreSafe(t *testing.T) {
	c := newComposeModel()
	c.contacts = nil
	c.knownAddrs = []string{"louise@client.example"}
	c.step = stepTo
	c.to.SetValue("louise")
	c.updateSuggestions()
	if len(c.suggestions) != 1 || c.suggestions[0] != "louise@client.example" {
		t.Errorf("suggestions = %v", c.suggestions)
	}
}

// Accepting a suggestion after a comma must keep the earlier recipients and
// insert the decorated form — which the send path already handles (Decorate
// skips parts containing '<', collectRcptTo extracts the bare address).
func TestComposeSuggestions_MultiRecipientInsert(t *testing.T) {
	s := contacts.Load(filepath.Join(t.TempDir(), "contacts"))
	s.HarvestField("Max Muster <max@muster.example>")

	c := newComposeModel()
	c.contacts = s
	c.step = stepTo
	c.to.SetValue("first@x.io, muster")
	c.updateSuggestions()
	if len(c.suggestions) == 0 {
		t.Fatal("no suggestion for name after comma")
	}
	c.suggestI = 0
	c.applySuggestion()
	got := c.to.Value()
	if !strings.HasPrefix(got, "first@x.io,") || !strings.Contains(got, "Max Muster <max@muster.example>") {
		t.Errorf("after applySuggestion: %q", got)
	}
}

// Sending must persist user-typed "Name <addr>" recipients into the contacts
// store so autocomplete knows them next time (no contacts file needed).
func TestHarvestTypedRecipients(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "contacts")
	s := contacts.Load(cachePath)
	m := Model{contacts: s}
	m.harvestTypedRecipients(
		"Max Muster <max@muster.example>, bare@x.io",
		"Cc Person <cc@x.io>",
		"Hidden Name <hidden@x.io>",
	)
	if got := s.Name("max@muster.example"); got != "Max Muster" {
		t.Errorf("To name not harvested: %q", got)
	}
	if got := s.Name("cc@x.io"); got != "Cc Person" {
		t.Errorf("Cc name not harvested: %q", got)
	}
	if got := s.Name("hidden@x.io"); got != "Hidden Name" {
		t.Errorf("Bcc name not harvested (cache is local-only): %q", got)
	}
	if got := s.Name("bare@x.io"); got != "" {
		t.Errorf("bare address must not gain a name: %q", got)
	}

	// Nil store: must be a no-op, not a panic.
	nilModel := Model{}
	nilModel.harvestTypedRecipients("A <a@b.io>")

	// harvestTypedRecipients persists via safeGo(SaveIfDirty) — wait for
	// the write before TempDir cleanup runs.
	waitForFile(t, cachePath)
}

const longSubject = "Why One-Shotting Doesn't Work for Real Data Engineering ft. Joseph Machado" // 76 cells

// Before the first WindowSizeMsg the inputs keep the 60-column default;
// afterwards they span the terminal minus the label column, with a floor.
func TestComposeSetWidth(t *testing.T) {
	c := newComposeModel()
	c.setWidth(0)
	if c.subject.Width != 60 {
		t.Fatalf("setWidth(0) changed width to %d, want 60", c.subject.Width)
	}
	c.setWidth(120)
	for name, f := range map[string]int{"to": c.to.Width, "cc": c.cc.Width, "bcc": c.bcc.Width, "subject": c.subject.Width} {
		if f != 120-composeLabelWidth-3 {
			t.Errorf("%s width = %d, want %d", name, f, 120-composeLabelWidth-3)
		}
	}
	c.setWidth(15)
	if c.subject.Width != 20 {
		t.Errorf("narrow terminal: width = %d, want floor 20", c.subject.Width)
	}
}

// A prefilled subject wider than the box shows its START (not the tail), and
// a terminal wide enough shows it whole; a short one keeps the cursor at the end.
func TestComposeLongPrefillShowsStart(t *testing.T) {
	c := newComposeModel() // width 60 < 76
	c.subject.SetValue(longSubject)
	c.showStartIfLong()
	if c.subject.Position() != 0 {
		t.Errorf("long subject: cursor at %d, want 0", c.subject.Position())
	}
	if v := c.subject.View(); !strings.Contains(v, "hy One-Shotting") {
		t.Errorf("long subject view should show the beginning, got %q", v)
	}

	c.setWidth(160)
	if v := c.subject.View(); !strings.Contains(v, "Doesn't Work for Real Data Engineering ft. Joseph Machado") {
		t.Errorf("wide terminal should show the whole subject, got %q", v)
	}

	short := newComposeModel()
	short.subject.SetValue("Re: hello")
	short.showStartIfLong()
	if short.subject.Position() != len("Re: hello") {
		t.Errorf("short subject: cursor at %d, want end %d", short.subject.Position(), len("Re: hello"))
	}
}

// Widening after the cursor sat at the end of an overflowing value must
// reset the scroll so the whole value is visible (offset recalculated).
func TestComposeWidenAfterOverflow(t *testing.T) {
	c := newComposeModel()
	c.subject.SetValue(longSubject) // cursor at end, scrolled to the tail at width 60
	if strings.Contains(c.subject.View(), "Why One") {
		t.Fatalf("precondition: width 60 should hide the start")
	}
	c.setWidth(120)
	if v := c.subject.View(); !strings.Contains(v, "Why One-Shotting") {
		t.Errorf("after widening, start should be visible, got %q", v)
	}
}

// The real limit is CharLimit (256), and it cuts at the END.
func TestComposeSubjectCharLimitCutsEnd(t *testing.T) {
	c := newComposeModel()
	long := strings.Repeat("abcdefghij", 30) // 300
	c.subject.SetValue(long)
	if got := c.subject.Value(); len(got) != 256 || got != long[:256] {
		t.Errorf("subject = %d chars (prefix kept: %v), want first 256", len(got), strings.HasPrefix(long, got))
	}
}
