package ui

import (
	"strings"
	"testing"
)

// :folders is the in-app replacement for logging role redirects to stderr,
// which bubbletea cannot isolate from its own screen.
func TestCmdlineFoldersRegistered(t *testing.T) {
	cmd := matchCmd("folders")
	if cmd == nil {
		t.Fatal(":folders is not registered")
	}
	if matchCmd("fld") == nil {
		t.Fatal(":fld alias is not registered")
	}
	// Without a connected client the command must say so instead of panicking or
	// claiming every name resolved (nil clients exist for imap_disabled accounts).
	m := &Model{}
	res, _ := cmd.run(m)
	mm, ok := res.(*Model)
	if !ok {
		t.Fatalf("run returned %T, want *Model", res)
	}
	if !strings.Contains(mm.status, "no IMAP connection") {
		t.Errorf("status = %q, want the no-connection notice", mm.status)
	}
	if !mm.isError {
		t.Errorf("isError = false, want true when there is nothing to report")
	}
}
