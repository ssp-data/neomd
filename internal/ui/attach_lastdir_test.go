package ui

import (
	"os"
	"path/filepath"
	"testing"
)

// TestAttachLastDir_RoundTrip pins that the pre-send picker reopens in the
// folder of the last picked attachment, and ignores stale/missing state.
func TestAttachLastDir_RoundTrip(t *testing.T) {
	tmp := t.TempDir()
	state := filepath.Join(tmp, "attach_lastdir")

	if got := readAttachLastDir(state); got != "" {
		t.Fatalf("missing state file: got %q, want empty", got)
	}

	shots := filepath.Join(tmp, "Screenshots")
	if err := os.Mkdir(shots, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAttachLastDir(state, filepath.Join(shots, "shot.png"))
	if got := readAttachLastDir(state); got != shots {
		t.Fatalf("got %q, want %q", got, shots)
	}

	// Folder deleted since → fall back to picker default.
	if err := os.Remove(shots); err != nil {
		t.Fatal(err)
	}
	if got := readAttachLastDir(state); got != "" {
		t.Fatalf("deleted dir: got %q, want empty", got)
	}
}
