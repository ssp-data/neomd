package ui

import (
	"testing"

	"github.com/sspaeti/neomd/internal/config"
)

// A [keys.inbox] override must reach the bubbles list widget: rebinding
// move_up frees the old key ("k") and the new one scrolls.
func TestApplyListKeymap_RebindsCursor(t *testing.T) {
	km, err := ResolveKeymap(map[Context]map[string][]string{
		CtxInbox: {"move_up": {"w"}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	l := newInboxList(80, 20, "Sent", "Drafts")
	applyListKeymap(&l, km)

	if got := l.KeyMap.CursorUp.Keys(); len(got) != 1 || got[0] != "w" {
		t.Fatalf("CursorUp keys = %v, want [w]", got)
	}
	// The dispatch must agree with the widget: "w" resolves to move_up and
	// the old "k" no longer does.
	if act, ok := km.Match(CtxInbox, "w"); !ok || act != "move_up" {
		t.Fatalf("dispatch: w → %q (ok=%v)", act, ok)
	}
	if _, ok := km.Match(CtxInbox, "k"); ok {
		t.Fatal("k must be freed by the override")
	}
}

// Ghost policy (route a): the bubbles GoToStart/GoToEnd defaults are
// disabled and PrevPage/NextPage are pinned to pgup/pgdn.
func TestApplyListKeymap_GhostPolicy(t *testing.T) {
	l := newInboxList(80, 20, "Sent", "Drafts")
	applyListKeymap(&l, DefaultKeymap())

	if l.KeyMap.GoToStart.Enabled() {
		t.Fatal("GoToStart must be disabled (g is the goto-chord prefix)")
	}
	if l.KeyMap.GoToEnd.Enabled() {
		t.Fatal("GoToEnd must be disabled (G is the inbox dispatch)")
	}
	if got := l.KeyMap.PrevPage.Keys(); len(got) != 1 || got[0] != "pgup" {
		t.Fatalf("PrevPage keys = %v, want [pgup] (the b default was a latent fallthrough)", got)
	}
}

// Nil Keymap is a no-op: hand-built test models keep the bubbles defaults.
func TestApplyListKeymap_NilIsNoOp(t *testing.T) {
	l := newInboxList(80, 20, "Sent", "Drafts")
	before := l.KeyMap.CursorUp.Keys()
	applyListKeymap(&l, nil)
	if len(l.KeyMap.CursorUp.Keys()) != len(before) {
		t.Fatal("nil keymap must not touch the defaults")
	}
}

// A reader scroll override reaches the viewport.
func TestApplyViewportKeymap_RebindsScroll(t *testing.T) {
	km, err := ResolveKeymap(map[Context]map[string][]string{
		CtxReader: {"move_down": {"x"}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	vp := newReader(80, 20)
	applyViewportKeymap(&vp, km)

	if got := vp.KeyMap.Down.Keys(); len(got) != 1 || got[0] != "x" {
		t.Fatalf("Down keys = %v, want [x]", got)
	}
}

// The end-to-end wiring the resize handler performs: a resolved keymap
// applied to freshly constructed widgets.
func TestNew_ModelInstallsKeymapIntoWidgets(t *testing.T) {
	cfg := &config.Config{}
	cfg.Keys.Contexts = map[string]map[string][]string{
		"inbox": {"move_up": {"w"}},
	}
	km, err := ResolveKeymap(keyOverrides(cfg))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	m := Model{keys: km, cfg: cfg}
	l := newInboxList(80, 20, "Sent", "Drafts")
	m.inbox = l
	applyListKeymap(&m.inbox, m.keys) // the resize-handler sequence

	if got := m.inbox.KeyMap.CursorUp.Keys(); len(got) != 1 || got[0] != "w" {
		t.Fatalf("inbox CursorUp keys = %v, want [w]", got)
	}
	if act, ok := m.keys.Match(CtxInbox, "w"); !ok || act != "move_up" {
		t.Fatalf("model keys: w → %q (ok=%v)", act, ok)
	}
}
