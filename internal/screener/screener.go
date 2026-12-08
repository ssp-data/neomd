// Package screener classifies email senders into inbox categories,
// mirroring the HEY-style screener used in the neomutt setup.
// It reads/writes the same plain-text allowlist files used by the
// existing notmuch_screening.sh and initial_screening.sh scripts.
package screener

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

// Category is the inbox bucket for a sender.
type Category int

const (
	CategoryToScreen    Category = iota // unknown — awaiting decision
	CategoryInbox                       // approved sender
	CategoryScreenedOut                 // blocked (known human/company)
	CategoryFeed                        // newsletter / feed
	CategoryPaperTrail                  // receipts / notifications
	CategorySpam                        // actual spam — never needs review
)

func (c Category) String() string {
	switch c {
	case CategoryInbox:
		return "Inbox"
	case CategoryScreenedOut:
		return "ScreenedOut"
	case CategoryFeed:
		return "Feed"
	case CategoryPaperTrail:
		return "PaperTrail"
	case CategorySpam:
		return "Spam"
	default:
		return "ToScreen"
	}
}

// Config maps each category to its list file path.
type Config struct {
	ScreenedIn  string
	ScreenedOut string
	Feed        string
	PaperTrail  string
	Spam        string
	Notify      string // optional: addresses (or @domain) to fire desktop notifications for
}

// Screener holds loaded allowlists in memory for fast classification.
//
// All exported methods are safe for concurrent use: mu guards every map.
// Auto-screen, background sync, search, notify, and TUI mutation paths all
// touch the same Screener, so we need explicit synchronisation — concurrent
// map writes panic in Go.
type Screener struct {
	mu          sync.RWMutex
	cfg         Config
	screenedIn  map[string]bool
	screenedOut map[string]bool
	feed        map[string]bool
	paperTrail  map[string]bool
	spam        map[string]bool
	notify      map[string]bool
	// stamps records each list file's stat at load time so Refresh can tell
	// when another process (a second TUI, Syncthing, a manual edit) changed
	// a list underneath this one.
	stamps map[string]fileStamp
}

// fileStamp identifies one observed version of a list file.
type fileStamp struct {
	info   os.FileInfo // nil when the file did not exist
	exists bool
}

func statStamp(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return fileStamp{}, nil
	}
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{info: info, exists: true}, nil
}

// same reports whether two stamps describe the same file version. Inode
// (SameFile) catches Syncthing's write-temp-then-rename, which can carry
// over the remote mtime; mtime and size catch in-place edits.
func (a fileStamp) same(b fileStamp) bool {
	if a.exists != b.exists {
		return false
	}
	if !a.exists {
		return true
	}
	return os.SameFile(a.info, b.info) &&
		a.info.ModTime().Equal(b.info.ModTime()) &&
		a.info.Size() == b.info.Size()
}

// Snapshot is a point-in-time copy of all screener list files and in-memory sets.
// It is used to roll back a failed screener operation.
type Snapshot struct {
	ScreenedIn  map[string]bool
	ScreenedOut map[string]bool
	Feed        map[string]bool
	PaperTrail  map[string]bool
	Spam        map[string]bool
}

// New loads all lists from the paths in cfg.
// Missing files are silently skipped (treated as empty).
func New(cfg Config) (*Screener, error) {
	s := &Screener{cfg: cfg}
	if err := s.loadAllLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// listPaths returns every configured list path (empty paths skipped).
func (s *Screener) listPaths() []string {
	var paths []string
	for _, p := range []string{s.cfg.ScreenedIn, s.cfg.ScreenedOut, s.cfg.Feed, s.cfg.PaperTrail, s.cfg.Spam, s.cfg.Notify} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// loadAllLocked (re)reads every list from disk into fresh sets and swaps
// them in only when all reads succeed, so a failed reload keeps the
// previous state. Each file is stat'ed before it is read: a write racing
// the read leaves a stale stamp, and the next Refresh reloads again.
// Caller must hold s.mu for writing (or own s exclusively, as New does).
func (s *Screener) loadAllLocked() error {
	sets := map[string]map[string]bool{}
	stamps := map[string]fileStamp{}
	for _, path := range s.listPaths() {
		st, err := statStamp(path)
		if err != nil {
			return fmt.Errorf("stat screener list %s: %w", path, err)
		}
		m := make(map[string]bool)
		if err := loadList(path, m); err != nil {
			return fmt.Errorf("load screener list %s: %w", path, err)
		}
		stamps[path] = st
		sets[path] = m
	}
	get := func(path string) map[string]bool {
		if m, ok := sets[path]; ok {
			return m
		}
		return make(map[string]bool)
	}
	s.screenedIn = get(s.cfg.ScreenedIn)
	s.screenedOut = get(s.cfg.ScreenedOut)
	s.feed = get(s.cfg.Feed)
	s.paperTrail = get(s.cfg.PaperTrail)
	s.spam = get(s.cfg.Spam)
	s.notify = get(s.cfg.Notify)
	s.stamps = stamps
	return nil
}

// Refresh reloads all lists from disk when any list file changed since it
// was last read (by another neomd instance, Syncthing, or a manual edit).
// It is cheap when nothing changed (one stat per list file). Returns true
// when a reload happened. On error the previous in-memory state is kept.
//
// Without this a long-running TUI keeps classifying against the lists as
// they were at startup, and would e.g. move a sender approved in another
// instance back to ToScreen.
func (s *Screener) Refresh() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked()
}

func (s *Screener) refreshLocked() (bool, error) {
	changed := false
	for _, path := range s.listPaths() {
		st, err := statStamp(path)
		if err != nil {
			return false, fmt.Errorf("stat screener list %s: %w", path, err)
		}
		if old, ok := s.stamps[path]; !ok || !old.same(st) {
			changed = true
			break
		}
	}
	if !changed {
		return false, nil
	}
	if err := s.loadAllLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// IsEmpty returns true when all screener lists are empty (no senders classified yet).
// This typically means neomd is running for the first time or lists were cleared.
func (s *Screener) IsEmpty() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.screenedIn) == 0 && len(s.screenedOut) == 0 &&
		len(s.feed) == 0 && len(s.paperTrail) == 0 && len(s.spam) == 0
}

// AllAddresses returns a deduplicated slice of all known email addresses
// from screened_in, feed, and papertrail lists. Useful for autocomplete.
// Excludes screened_out and spam since you wouldn't want to email those.
func (s *Screener) AllAddresses() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]bool)
	var addrs []string
	for _, m := range []map[string]bool{s.screenedIn, s.feed, s.paperTrail} {
		for addr := range m {
			if !seen[addr] {
				seen[addr] = true
				addrs = append(addrs, addr)
			}
		}
	}
	return addrs
}

// Classify returns the category for a given "from" email address.
// The address is normalised to lowercase before matching.
//
// List entries can be either an exact email ("john@ssp.sh") or a domain
// prefixed with "@" ("@ssp.sh") that matches any address at that domain.
// Exact matches always win over domain matches: an exact entry in any list
// is consulted before the @-domain entries in the same priority pass, but
// crucially the per-list priority itself (spam > out > feed > papertrail >
// in) is preserved across both passes by iterating the lists in order twice.
func (s *Screener) Classify(from string) Category {
	s.mu.RLock()
	defer s.mu.RUnlock()
	addr := normalise(from)
	switch {
	case s.spam[addr]:
		return CategorySpam
	case s.screenedOut[addr]:
		return CategoryScreenedOut
	case s.feed[addr]:
		return CategoryFeed
	case s.paperTrail[addr]:
		return CategoryPaperTrail
	case s.screenedIn[addr]:
		return CategoryInbox
	}
	// No exact match — try @domain entries in the same priority order so a
	// per-address override remains stronger than a domain rule.
	switch {
	case domainMatch(addr, s.spam):
		return CategorySpam
	case domainMatch(addr, s.screenedOut):
		return CategoryScreenedOut
	case domainMatch(addr, s.feed):
		return CategoryFeed
	case domainMatch(addr, s.paperTrail):
		return CategoryPaperTrail
	case domainMatch(addr, s.screenedIn):
		return CategoryInbox
	default:
		return CategoryToScreen
	}
}

// ClassifyDebug is like Classify but also returns the normalised address used
// for the lookup, for diagnostic purposes.
func (s *Screener) ClassifyDebug(from string) (Category, string) {
	addr := normalise(from)
	return s.Classify(from), addr
}

// ShouldNotify reports whether a desktop notification should fire for this
// sender. True when from (or its domain via "@domain.tld") is in notify.txt.
// Independent of the screening Category: notify and screening are orthogonal.
func (s *Screener) ShouldNotify(from string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.notify) == 0 {
		return false
	}
	return matchAddr(normalise(from), s.notify)
}

// matchAddr returns true if addr is in set, either as an exact email or as
// a "@domain" entry covering its domain. addr must already be normalised.
func matchAddr(addr string, set map[string]bool) bool {
	if set[addr] {
		return true
	}
	return domainMatch(addr, set)
}

// AddNotify appends a sender (or "@domain" entry) to notify.txt.  No-op when
// the entry is already present or when no notify list is configured.
// Independent of the screening category — does not touch screened_in /
// screened_out / feed / papertrail / spam.
func (s *Screener) AddNotify(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Notify == "" {
		return fmt.Errorf("notify list path not configured (set [screener].notify in config.toml)")
	}
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	return s.addToList(s.cfg.Notify, s.notify, from)
}

// RemoveNotify deletes a sender (or "@domain" entry) from notify.txt.
func (s *Screener) RemoveNotify(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Notify == "" {
		return nil
	}
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	return s.removeFromList(s.cfg.Notify, s.notify, from)
}

// domainMatch returns true only via the "@domain" form (skipping the exact
// check). Used by Classify so that the priority loop can be split into an
// exact-match pass first, then a domain-match pass.
func domainMatch(addr string, set map[string]bool) bool {
	if i := strings.IndexByte(addr, '@'); i >= 0 {
		return set[addr[i:]]
	}
	return false
}

// Approve adds addr to screened_in.txt and removes it from all conflicting lists.
func (s *Screener) Approve(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	snap := s.snapshotLocked()
	if err := s.removeFromList(s.cfg.ScreenedOut, s.screenedOut, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Feed, s.feed, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.PaperTrail, s.paperTrail, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Spam, s.spam, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.addToList(s.cfg.ScreenedIn, s.screenedIn, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	return nil
}

// Block adds addr to screened_out.txt and removes it from all conflicting lists.
func (s *Screener) Block(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	snap := s.snapshotLocked()
	if err := s.removeFromList(s.cfg.ScreenedIn, s.screenedIn, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Feed, s.feed, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.PaperTrail, s.paperTrail, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Spam, s.spam, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.addToList(s.cfg.ScreenedOut, s.screenedOut, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	return nil
}

// MarkSpam adds addr to spam.txt and removes it from all conflicting lists.
func (s *Screener) MarkSpam(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	snap := s.snapshotLocked()
	if err := s.removeFromList(s.cfg.ScreenedIn, s.screenedIn, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.ScreenedOut, s.screenedOut, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Feed, s.feed, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.PaperTrail, s.paperTrail, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.addToList(s.cfg.Spam, s.spam, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	return nil
}

// MarkFeed adds addr to feed.txt and removes it from all conflicting lists.
func (s *Screener) MarkFeed(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	snap := s.snapshotLocked()
	if err := s.removeFromList(s.cfg.ScreenedIn, s.screenedIn, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.ScreenedOut, s.screenedOut, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.PaperTrail, s.paperTrail, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Spam, s.spam, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.addToList(s.cfg.Feed, s.feed, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	return nil
}

// MarkPaperTrail adds addr to papertrail.txt and removes it from all conflicting lists.
func (s *Screener) MarkPaperTrail(from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return err
	}
	snap := s.snapshotLocked()
	if err := s.removeFromList(s.cfg.ScreenedIn, s.screenedIn, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.ScreenedOut, s.screenedOut, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Feed, s.feed, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.removeFromList(s.cfg.Spam, s.spam, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	if err := s.addToList(s.cfg.PaperTrail, s.paperTrail, from); err != nil {
		s.restoreLocked(snap, from)
		return err
	}
	return nil
}

func cloneSet(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// Snapshot captures the current screener state so a caller can roll back.
// It refreshes from disk first so the snapshot reflects the files as they
// are now, not as they were when this instance started; a refresh error is
// ignored (the snapshot then reflects the last successfully loaded state).
func (s *Screener) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.refreshLocked()
	return s.snapshotLocked()
}

// snapshotLocked is the lock-free variant for callers that already hold s.mu.
func (s *Screener) snapshotLocked() Snapshot {
	return Snapshot{
		ScreenedIn:  cloneSet(s.screenedIn),
		ScreenedOut: cloneSet(s.screenedOut),
		Feed:        cloneSet(s.feed),
		PaperTrail:  cloneSet(s.paperTrail),
		Spam:        cloneSet(s.spam),
	}
}

// Restore rolls the screener lists back to snapshot for the given senders
// ("Name <addr>", bare addresses or "@domain" entries). Only those entries
// are touched, by the same line-level add/remove the mutations use, so
// entries other instances added meanwhile — and comments and ordering in
// the files — survive. With no senders every entry that differs from the
// snapshot is reverted (the old whole-state behaviour; avoid when other
// instances may be writing the lists).
//
// Errors don't stop the rollback: every entry is attempted and the errors
// are joined.
func (s *Screener) Restore(snapshot Snapshot, senders ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(senders) > 0 {
		// Pick up concurrent edits first so the per-entry diff below runs
		// against the files as they are now.
		_, _ = s.refreshLocked()
	}
	return s.restoreLocked(snapshot, senders...)
}

// restoreLocked is the lock-free variant for callers that already hold s.mu.
func (s *Screener) restoreLocked(snapshot Snapshot, senders ...string) error {
	lists := []struct {
		path string
		cur  map[string]bool
		want map[string]bool
	}{
		{s.cfg.ScreenedIn, s.screenedIn, snapshot.ScreenedIn},
		{s.cfg.ScreenedOut, s.screenedOut, snapshot.ScreenedOut},
		{s.cfg.Feed, s.feed, snapshot.Feed},
		{s.cfg.PaperTrail, s.paperTrail, snapshot.PaperTrail},
		{s.cfg.Spam, s.spam, snapshot.Spam},
	}
	var errs []error
	for _, l := range lists {
		var addrs []string
		if len(senders) > 0 {
			for _, from := range senders {
				addrs = append(addrs, normalise(from))
			}
		} else {
			for a := range l.cur {
				addrs = append(addrs, a)
			}
			for a := range l.want {
				if !l.cur[a] {
					addrs = append(addrs, a)
				}
			}
		}
		for _, a := range addrs {
			var err error
			switch {
			case l.cur[a] && !l.want[a]:
				err = s.removeFromList(l.path, l.cur, a)
			case !l.cur[a] && l.want[a]:
				err = s.addToList(l.path, l.cur, a)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// removeFromList deletes addr from the file and in-memory set if present.
func (s *Screener) removeFromList(path string, m map[string]bool, from string) error {
	addr := normalise(from)
	if !m[addr] {
		return nil // not in list, nothing to do
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		delete(m, addr)
		return nil
	}
	if err != nil {
		return err
	}
	var keep []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		// Compare the parsed entry (inline "# comment" stripped, exactly as
		// loadList reads it); comparing the raw line would leave
		// `addr  # note` in the file, and the next Refresh would bring the
		// removed sender back.
		if entry, ok := parseEntry(line); !ok || entry != addr {
			keep = append(keep, line)
		}
	}
	f.Close()
	if err := sc.Err(); err != nil {
		return err
	}
	content := ""
	if len(keep) > 0 {
		content = strings.Join(keep, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	delete(m, addr)
	return nil
}

func (s *Screener) addToList(path string, m map[string]bool, from string) error {
	addr := normalise(from)
	if m[addr] {
		return nil // already present
	}
	if err := appendLine(path, addr); err != nil {
		return err
	}
	m[addr] = true
	return nil
}

// loadList reads a one-address-per-line file into a set.  Full-line and
// inline "# comment" suffixes are stripped — `addr@example.com  # note`
// stores `addr@example.com`, matching the documented examples.
func loadList(path string, m map[string]bool) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if entry, ok := parseEntry(sc.Text()); ok {
			m[entry] = true
		}
	}
	return sc.Err()
}

// parseEntry returns the normalised list entry on one line, or ok=false for
// blank and comment-only lines. An inline "# comment" suffix is stripped.
func parseEntry(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if i := strings.IndexByte(line, '#'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return "", false
	}
	return normalise(line), true
}

// appendLine appends a single line to path, creating the file if needed.
func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	// A hand-edited file may lack a final newline; appending straight after
	// it would glue the new entry onto the last one.
	if needsLeadingNewline(path) {
		line = "\n" + line
	}
	_, err = fmt.Fprintln(f, line)
	return err
}

// normalise extracts the email address from a From header value and
// lowercases it.  Handles "Name <addr>" and bare "addr" forms.
func normalise(from string) string {
	from = strings.TrimSpace(from)
	if i := strings.IndexByte(from, '<'); i >= 0 {
		j := strings.IndexByte(from, '>')
		if j > i {
			from = from[i+1 : j]
		}
	}
	return strings.ToLower(strings.TrimSpace(from))
}

// needsLeadingNewline reports whether path is non-empty and does not end in
// a newline.
func needsLeadingNewline(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	buf := make([]byte, 1)
	if _, err := f.ReadAt(buf, info.Size()-1); err != nil {
		return false
	}
	return buf[0] != '\n'
}
