package screener

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sspaeti/neomd/internal/config"
	"github.com/sspaeti/neomd/internal/imap"
)

// These tests model two neomd instances (two TUIs, or a TUI plus Syncthing
// delivering an edit) sharing the same list files. Before Refresh existed,
// each instance only read the lists at startup, so the older one kept
// classifying against stale lists and could roll back entries it never saw.

func multiCfg(dir string) Config {
	return Config{
		ScreenedIn:  filepath.Join(dir, "screened_in.txt"),
		ScreenedOut: filepath.Join(dir, "screened_out.txt"),
		Feed:        filepath.Join(dir, "feed.txt"),
		PaperTrail:  filepath.Join(dir, "papertrail.txt"),
		Spam:        filepath.Join(dir, "spam.txt"),
		Notify:      filepath.Join(dir, "notify.txt"),
	}
}

func mustNew(t *testing.T, cfg Config) *Screener {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestRefresh_PicksUpOtherInstanceChanges(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	a := mustNew(t, cfg) // long-running TUI
	b := mustNew(t, cfg) // second TUI

	if err := b.Approve("Ranjan.Moses@example.com"); err != nil {
		t.Fatal(err)
	}
	// a hasn't refreshed yet: still the stale view.
	if got := a.Classify("ranjan.moses@example.com"); got != CategoryToScreen {
		t.Fatalf("before refresh got %v, want ToScreen (stale)", got)
	}
	changed, err := a.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("Refresh reported no change after another instance wrote")
	}
	if got := a.Classify("Ranjan Moses <Ranjan.Moses@example.com>"); got != CategoryInbox {
		t.Fatalf("after refresh got %v, want Inbox", got)
	}
	// Nothing changed since: second refresh is a no-op.
	if changed, _ := a.Refresh(); changed {
		t.Fatal("Refresh reported a change when files were untouched")
	}
}

func TestRefresh_DetectsReplaceByRename(t *testing.T) {
	// Syncthing writes a temp file and renames it over the original, and
	// may set the remote mtime; the inode change must still be noticed.
	dir := t.TempDir()
	cfg := multiCfg(dir)
	if err := os.WriteFile(cfg.ScreenedIn, []byte("old@example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := mustNew(t, cfg)
	info, _ := os.Stat(cfg.ScreenedIn)

	tmp := filepath.Join(dir, ".syncthing.tmp")
	if err := os.WriteFile(tmp, []byte("new@example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Same size and mtime as the original: only the inode differs.
	if err := os.Chtimes(tmp, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, cfg.ScreenedIn); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.Refresh(); err != nil || !changed {
		t.Fatalf("Refresh = %v, %v; want true, nil", changed, err)
	}
	if s.Classify("new@example.com") != CategoryInbox || s.Classify("old@example.com") != CategoryToScreen {
		t.Fatal("renamed-in file content not loaded")
	}
}

func TestClassifyForScreen_UsesFreshLists(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	a := mustNew(t, cfg)
	b := mustNew(t, cfg)
	if err := b.Approve("friend@example.com"); err != nil {
		t.Fatal(err)
	}
	// Simulate the hand edit in nvim too.
	if err := os.WriteFile(cfg.Feed, []byte("news@example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}

	moves, err := ClassifyForScreen(a, testEmails("friend@example.com", "news@example.com"), testFolders())
	if err != nil {
		t.Fatal(err)
	}
	dst := map[string]string{}
	for _, mv := range moves {
		dst[mv.Email.From] = mv.Dst
	}
	if d, ok := dst["friend@example.com"]; ok {
		t.Fatalf("approved sender moved to %q; want it left in Inbox", d)
	}
	if dst["news@example.com"] != testFolders().Feed {
		t.Fatalf("feed sender dst = %q, want %q", dst["news@example.com"], testFolders().Feed)
	}
}

func TestMutation_StaleInstanceKeepsOtherEntries(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	a := mustNew(t, cfg)
	b := mustNew(t, cfg)

	if err := b.Approve("x@example.com"); err != nil {
		t.Fatal(err)
	}
	// a was stale; its own mutation must refresh first and not drop x.
	if err := a.Block("y@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := a.Classify("x@example.com"); got != CategoryInbox {
		t.Fatalf("a sees x as %v, want Inbox", got)
	}
	if !strings.Contains(readFile(t, cfg.ScreenedIn), "x@example.com") {
		t.Fatal("x@example.com lost from screened_in.txt")
	}
	// And b, the other way round, sees a's block before acting.
	if err := b.MarkFeed("z@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := b.Classify("y@example.com"); got != CategoryScreenedOut {
		t.Fatalf("b sees y as %v, want ScreenedOut", got)
	}
}

func TestRestore_ScopedToSendersKeepsConcurrentEntriesAndComments(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	original := "# my approved senders\nkeep@example.com  # colleague\n"
	if err := os.WriteFile(cfg.ScreenedIn, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	a := mustNew(t, cfg)
	b := mustNew(t, cfg)

	snap := a.Snapshot()
	if err := a.Approve("batch@example.com"); err != nil {
		t.Fatal(err)
	}
	// Meanwhile another instance approves someone else.
	if err := b.Approve("other@example.com"); err != nil {
		t.Fatal(err)
	}
	// The batch's IMAP move failed: roll back just its sender.
	if err := a.Restore(snap, "Batch <batch@example.com>"); err != nil {
		t.Fatal(err)
	}

	got := readFile(t, cfg.ScreenedIn)
	if strings.Contains(got, "batch@example.com") {
		t.Fatalf("rolled-back sender still in file:\n%s", got)
	}
	if !strings.Contains(got, "other@example.com") {
		t.Fatalf("concurrent entry wiped by rollback:\n%s", got)
	}
	if !strings.HasPrefix(got, original) {
		t.Fatalf("comments/order not preserved:\n%s", got)
	}
	if a.Classify("other@example.com") != CategoryInbox || a.Classify("batch@example.com") != CategoryToScreen {
		t.Fatal("in-memory state does not match rollback")
	}
}

func TestRestore_RevertsMoveBetweenLists(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	s := mustNew(t, cfg)
	if err := s.MarkFeed("n@example.com"); err != nil {
		t.Fatal(err)
	}
	snap := s.Snapshot()
	if err := s.MarkSpam("n@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(snap, "n@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := s.Classify("n@example.com"); got != CategoryFeed {
		t.Fatalf("got %v, want Feed", got)
	}
	if strings.Contains(readFile(t, cfg.Spam), "n@example.com") {
		t.Fatal("spam.txt still has the entry")
	}
	fresh := mustNew(t, cfg)
	if got := fresh.Classify("n@example.com"); got != CategoryFeed {
		t.Fatalf("on disk got %v, want Feed", got)
	}
}

func TestRemove_StripsEntryWithInlineComment(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	if err := os.WriteFile(cfg.ScreenedIn, []byte("bob@example.com  # old friend\nalice@example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := mustNew(t, cfg)
	if err := s.Block("bob@example.com"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readFile(t, cfg.ScreenedIn), "bob@") {
		t.Fatal("commented entry left in screened_in.txt")
	}
	// A reload must not resurrect him in screened_in.
	if changed, err := s.Refresh(); err != nil {
		t.Fatal(err)
	} else if !changed {
		t.Fatal("expected reload after own writes")
	}
	if got := mustNew(t, cfg).Classify("bob@example.com"); got != CategoryScreenedOut {
		t.Fatalf("on disk got %v, want ScreenedOut", got)
	}
	if !strings.Contains(readFile(t, cfg.ScreenedIn), "alice@example.com") {
		t.Fatal("unrelated entry removed")
	}
}

func TestAppend_FileWithoutTrailingNewline(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	if err := os.WriteFile(cfg.ScreenedIn, []byte("last@example.com"), 0600); err != nil {
		t.Fatal(err)
	}
	s := mustNew(t, cfg)
	if err := s.Approve("new@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, cfg.ScreenedIn); got != "last@example.com\nnew@example.com\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestNotify_RefreshedBeforeWrite(t *testing.T) {
	cfg := multiCfg(t.TempDir())
	a := mustNew(t, cfg)
	b := mustNew(t, cfg)
	if err := b.AddNotify("boss@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := a.AddNotify("boss@example.com"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(readFile(t, cfg.Notify), "boss@example.com"); n != 1 {
		t.Fatalf("entry written %d times, want 1 (stale instance duplicated it)", n)
	}
}

func testFolders() config.FoldersConfig {
	return config.FoldersConfig{
		Inbox: "INBOX", ToScreen: "ToScreen", ScreenedOut: "ScreenedOut",
		Feed: "Feed", PaperTrail: "PaperTrail", Spam: "Spam", Trash: "Trash",
	}
}

func testEmails(froms ...string) []imap.Email {
	out := make([]imap.Email, len(froms))
	for i, f := range froms {
		out[i] = imap.Email{UID: uint32(i + 1), From: f, Subject: "t"}
	}
	return out
}
