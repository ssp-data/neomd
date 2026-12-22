package ui

import (
	"strings"
	"testing"

	"github.com/sspaeti/neomd/internal/config"
)

// The defaults must resolve without conflicts: the panic inside
// DefaultKeymap is the first line of defense, this pins a few invariants.
func TestDefaultKeymap_Resolves(t *testing.T) {
	km := DefaultKeymap()
	if _, ok := km.Match(CtxInbox, "open_email"); ok {
		t.Fatalf("open_email is an action, not a key")
	}
	if _, ok := km.Match(CtxInbox, "l"); !ok {
		t.Fatal("default inbox: l should resolve to open_email")
	}
	if _, ok := km.Match(CtxInbox, "ç"); ok {
		t.Fatal("ç should not be bound by default")
	}
}

func TestDefaultKeymap_CrossContextKeysAreIndependent(t *testing.T) {
	km := DefaultKeymap()
	// "e" opens the editor in the reader and re-opens it on pre-send —
	// the same key, different contexts, both valid.
	if _, ok := km.Match(CtxReader, "e"); !ok {
		t.Fatal("reader: e should resolve")
	}
	if _, ok := km.Match(CtxPresend, "e"); !ok {
		t.Fatal("presend: e should resolve")
	}
}

func TestResolveKeymap_OverrideReplacesKeyList(t *testing.T) {
	km, err := ResolveKeymap(map[Context]map[string][]string{
		CtxInbox: {"open_email": {"enter", "ç"}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if _, ok := km.Match(CtxInbox, "ç"); !ok {
		t.Fatal("override: ç should resolve to open_email")
	}
	if _, ok := km.Match(CtxInbox, "l"); ok {
		t.Fatal("override: l must be freed (the override replaces the list)")
	}
	if keys := km.KeysFor(CtxInbox, "open_email"); len(keys) != 2 || keys[0] != "enter" || keys[1] != "ç" {
		t.Fatalf("override: open_email keys = %v", keys)
	}
}

func TestResolveKeymap_UnknownActionFails(t *testing.T) {
	_, err := ResolveKeymap(map[Context]map[string][]string{
		CtxInbox: {"frobnicate": {"j"}},
	})
	if err == nil || !strings.Contains(err.Error(), `unknown action "frobnicate"`) {
		t.Fatalf("want unknown-action error, got %v", err)
	}
}

func TestResolveKeymap_CrossActionKeyConflictFails(t *testing.T) {
	_, err := ResolveKeymap(map[Context]map[string][]string{
		CtxInbox: {"archive": {"l"}}, // l is open_email's alias
	})
	if err == nil || !strings.Contains(err.Error(), `claimed by both`) {
		t.Fatalf("want key-conflict error, got %v", err)
	}
}

func TestResolveKeymap_SameActionRepeatIsNoOp(t *testing.T) {
	km, err := ResolveKeymap(map[Context]map[string][]string{
		CtxInbox: {"open_email": {"enter", "enter"}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if keys := km.KeysFor(CtxInbox, "open_email"); len(keys) != 1 {
		t.Fatalf("repeated alias should deduplicate, got %v", keys)
	}
}

// config.Keys parsing: scalar and list bindings normalize to lists.
// Lives in package config — parseKeysConfig is a config-internal pass;
// the UI side only sees the normalized cfg.Keys.Contexts.

// Round-trip: config overrides resolve into a working Keymap.
func TestResolveKeymap_FromConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Keys.Contexts = map[string]map[string][]string{
		"inbox": {"open_email": {"enter", "ç"}},
	}
	overrides := map[Context]map[string][]string{}
	for ctx, actions := range cfg.Keys.Contexts {
		overrides[Context(ctx)] = actions
	}
	km, err := ResolveKeymap(overrides)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if _, ok := km.Match(CtxInbox, "ç"); !ok {
		t.Fatal("ç should resolve after the config round-trip")
	}
}
