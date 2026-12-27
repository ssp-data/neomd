// Package ui contains the bubbletea TUI model for neomd.
package ui

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/sspaeti/neomd/internal/calendar"
	"github.com/sspaeti/neomd/internal/config"
	"github.com/sspaeti/neomd/internal/contacts"
	"github.com/sspaeti/neomd/internal/editor"
	"github.com/sspaeti/neomd/internal/imap"
	"github.com/sspaeti/neomd/internal/listmonk"
	"github.com/sspaeti/neomd/internal/merge"
	"github.com/sspaeti/neomd/internal/notify"
	"github.com/sspaeti/neomd/internal/render"
	"github.com/sspaeti/neomd/internal/schedule"
	"github.com/sspaeti/neomd/internal/screener"
	"github.com/sspaeti/neomd/internal/smtp"
)

// viewState is the current screen.
type viewState int

const (
	stateInbox       viewState = iota
	stateReading               // reading a single email
	stateCompose               // composing a new email
	statePresend               // pre-send review: add attachments, then send or edit again
	stateHelp                  // help overlay
	stateWelcome               // first-run welcome popup
	stateReaction              // emoji reaction picker
	stateContacts              // contacts picker (space c)
	stateTags                  // IMAP keyword tag picker (space t)
	stateNote                  // private per-email note popup (space n)
	stateKeywordTest           // IMAP keyword support probe dialog (:tt)
)

// async message types
type (
	emailsLoadedMsg struct {
		emails  []imap.Email
		folder  string
		account string // account the fetch ran for; "" = active account
	}
	bodyLoadedMsg struct {
		email       *imap.Email
		body        string
		rawHTML     string // original HTML part, empty for plain-text emails
		webURL      string // canonical "view online" URL (List-Post header or plain-text preamble)
		attachments []imap.Attachment
		references  string // References header for email threading
		spyPixels   imap.SpyPixelInfo
	}
	sendDoneMsg struct {
		err           error
		warning       string
		info          string // non-error informational message (e.g. Listmonk success)
		replyToUID    uint32 // set \Answered on this email after send
		replyToFolder string
		isReaction    bool // true for emoji reactions (ctrl+e): never touch pre-send draft/state
	}
	screenDoneMsg     struct{ err error }
	autoScreenDoneMsg struct {
		moved   int
		err     error
		removed []removalKey // optimistic rows this MOVE run covers (set by releaseOnDone)
	}
	deepScreenReadyMsg struct {
		moves []autoScreenMove
		total int
	}
	// deepScreenCountMsg is returned by phase-1: UID SEARCH finished, total known.
	deepScreenCountMsg struct {
		uids  []uint32
		total int
	}
	// deepScreenBatchMsg carries accumulated results between batches.
	deepScreenBatchMsg struct {
		emails    []imap.Email // accumulated so far
		remaining []uint32     // UIDs not yet fetched
		total     int
	}
	// resetToScreenReadyMsg is returned once we know how many emails are in ToScreen.
	resetToScreenReadyMsg struct{ uids []uint32 }
	// spyScanProgressMsg reports results of :scan-spy-pixels.
	spyScanProgressMsg struct {
		spyKeys     []string // keys where spy pixels were found
		scannedKeys []string // all keys that were scanned (for cache)
		scanned     int
		total       int
		found       int
		done        bool
		err         error
	}
	// folderCountsMsg carries unseen counts for watched folder tabs.
	folderCountsMsg struct{ counts map[string]int }
	// deleteAllReadyMsg carries UIDs to permanently delete after y/n confirm.
	deleteAllReadyMsg struct {
		uids   []uint32
		folder string
	}
	// ensureFoldersDoneMsg reports which folders were created.
	ensureFoldersDoneMsg struct {
		created []string
		err     error
	}
	moveDoneMsg struct {
		err  error
		undo []undoMove
	}
	batchDoneMsg struct {
		err     error
		undo    []undoMove
		removed []removalKey // optimistic rows this MOVE run covers (set by releaseOnDone)
	}
	undoDoneMsg struct{}
	// toggleSeenDoneMsg reports the STOREs of one n press. ops[:done] reached
	// the server; ops[done:] did not (err set) and must be reverted locally.
	toggleSeenDoneMsg struct {
		account string
		ops     []seenOp
		done    int
		err     error
	}
	errMsg struct{ err error }
	// folderErrMsg is fetchFolderCmd's failure: it names the folder and
	// account so the handler can tell a stale failure from the visible one.
	folderErrMsg struct {
		folder  string
		account string
		err     error
	}
	// moreEmailsLoadedMsg is loadMoreCmd's result: the next page of older
	// emails of folder (nil when everything is loaded), or the fetch error.
	moreEmailsLoadedMsg struct {
		folder  string
		account string
		emails  []imap.Email
		err     error
	}
	// background sync (runs every bgSyncInterval while neomd is open)
	bgSyncTickMsg     struct{}
	bgInboxFetchedMsg struct {
		emails  []imap.Email
		account string // account the fetch ran for (cache key)
	}
	bgScreenDoneMsg struct{ moved, total int }

	// folderPrefetchedMsg carries one background-fetched folder for the cache
	// only (never the visible list) and the folders still to prefetch.
	folderPrefetchedMsg struct {
		account   string
		folder    string
		emails    []imap.Email // nil on error; the folder simply stays uncached
		remaining []string
	}

	// bgVipFolderFetchedMsg carries a non-Inbox folder fetch used purely to
	// dispatch desktop notifications for VIP senders whose mail the daemon
	// (or any other sync path) may have already moved out of Inbox.
	bgVipFolderFetchedMsg struct {
		folder string
		emails []imap.Email
	}
	// mark-as-read timer (fires after N seconds in reader)
	markAsReadTimerMsg struct {
		uid    uint32
		folder string
	}
	// attachPickDoneMsg carries paths selected via the file picker (yazi etc.)
	attachPickDoneMsg struct{ paths []string }
	// bulkProgressMsg is sent during long-running batch operations to update the status bar.
	bulkProgressMsg struct {
		moved, total int
		label        string
	}
	saveDraftDoneMsg struct{ err error }
	// scheduleDoneMsg reports the result of queuing a send-later message.
	scheduleDoneMsg struct {
		at  time.Time
		err error
	}
	attachOpenDoneMsg struct {
		path      string
		err       error
		dangerous bool   // true if file was saved but NOT auto-opened
		reason    string // why it was flagged (shown in status bar)
	}
	// attachmentFetchedMsg carries a lazily downloaded attachment part
	// (large mail leaves attachments on the server until asked for) and the
	// action to run once its data is in place: "open", "ics", "rsvp:a|d|t".
	// folder+uid name the email the download was started on; a result for
	// any other email (the user opened another one meanwhile) is dropped.
	attachmentFetchedMsg struct {
		account string
		folder  string
		uid     uint32
		idx     int
		data    []byte
		err     error
		then    string
	}
	emlDownloadedMsg struct {
		path string
		err  error
	}
	// rawHeadersMsg carries the header block fetched for <space>h / <space>u.
	// action is "show" (toggle the header view) or "unsubscribe".
	rawHeadersMsg struct {
		headers string
		action  string
		err     error
	}
	editorDoneMsg struct {
		to, cc, bcc, from, subject, body string
		invalidHeaders                   []editor.InvalidHeaderLine
		err                              error
		// aborted is true when the file was unchanged (ZQ / :q! / ZZ without
		// edits). body then carries the raw file content so the editor can be
		// reopened as it was from the discard prompt.
		aborted bool
	}
)

// bulkOp tracks progress of long-running batch operations.
// Shared by pointer between the model (reader) and goroutines (writer).
type bulkOp struct {
	moved atomic.Int64
	total int64
	label string // "Screening", "Moving", etc.
}

const maxUndoStack = 20

func (m Model) newBulkOp(label string, total int) *bulkOp {
	if total <= m.cfg.UI.BulkThreshold() {
		return nil // small batches don't need progress tracking
	}
	return &bulkOp{label: label, total: int64(total)}
}

func (b *bulkOp) String() string {
	if b == nil {
		return ""
	}
	return fmt.Sprintf("%s: %d/%d…", b.label, b.moved.Load(), b.total)
}

// startBulk initializes a bulk progress tracker. Call before launching batch commands.
func (m *Model) startBulk(label string, total int) {
	m.bulkProgress = m.newBulkOp(label, total)
}

// Version is set by main.go at startup (from build-time ldflags).
var Version = "dev"

// MailtoParams holds pre-filled compose fields from a mailto: URI.
// When non-nil, the TUI starts directly in compose mode.
type MailtoParams struct {
	To      string
	CC      string
	BCC     string
	Subject string
	Body    string
}

// neomdTempDir returns /tmp/neomd/, creating it if needed.
// Using a dedicated subdirectory keeps temp files discoverable (e.g. recovering
// a draft after a crash) and avoids cluttering /tmp/.
func neomdTempDir() string {
	dir := filepath.Join(os.TempDir(), "neomd")
	os.MkdirAll(dir, 0o700) //nolint
	return dir
}

func detectStartupNotice() string {
	_, hasYazi := exec.LookPath("yazi")
	home, _ := os.UserHomeDir()
	customLua := filepath.Join(home, ".config", "nvim", "lua", "sspaeti", "custom.lua")
	_, customLuaErr := os.Stat(customLua)

	switch {
	case hasYazi != nil && customLuaErr != nil:
		return "Optional inline <leader>a attachments in nvim are unavailable: install yazi and add the custom.lua integration. Pre-send 'a' still works."
	case hasYazi != nil:
		return "Optional inline <leader>a attachments in nvim are unavailable: install yazi. Pre-send 'a' still works."
	case customLuaErr != nil:
		return "Optional inline <leader>a attachments in nvim are not configured. Add the custom.lua integration if you want that workflow; pre-send 'a' still works."
	default:
		return ""
	}
}

// backupFile holds a backup's full path and modification time.
type backupFile struct {
	path    string
	modTime time.Time
}

// listBackupsByAge returns files in dir sorted oldest-first.
func listBackupsByAge(dir string) []backupFile {
	entries, _ := os.ReadDir(dir)
	files := make([]backupFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, backupFile{
			path:    filepath.Join(dir, e.Name()),
			modTime: info.ModTime(),
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modTime.Before(files[j].modTime) })
	return files
}

// backupDraft copies a compose temp file to ~/.cache/neomd/drafts/ before it is
// deleted. Keeps at most maxBackups files, pruning the oldest.
func backupDraft(tmpPath string, maxBackups int) {
	if maxBackups <= 0 {
		return // disabled
	}
	dir := config.DraftsBackupDir()
	dst := filepath.Join(dir, filepath.Base(tmpPath))
	src, err := os.ReadFile(tmpPath)
	if err != nil || len(src) == 0 {
		return
	}
	_ = os.WriteFile(dst, src, 0o600)

	// Prune oldest if over limit.
	files := listBackupsByAge(dir)
	for i := 0; i < len(files)-maxBackups; i++ {
		_ = os.Remove(files[i].path)
	}
}

// maskEmail masks the local part of an email address: "user@example.com" → "u***@example.com".
// For "Name <email>" format, masks the email part only.
func maskEmail(s string) string {
	// Extract email from "Name <email>" format
	email := s
	prefix := ""
	if i := strings.LastIndex(s, "<"); i >= 0 {
		if j := strings.Index(s[i:], ">"); j >= 0 {
			prefix = s[:i]
			email = s[i+1 : i+j]
		}
	}
	// Mask local part
	at := strings.Index(email, "@")
	if at <= 0 {
		return s // not an email, return as-is
	}
	local := email[:at]
	domain := email[at:]
	masked := string(local[0]) + "***" + domain
	if prefix != "" {
		return prefix + "<" + masked + ">"
	}
	return masked
}

// writeDebugReport generates a diagnostic report and opens it in the reader.
func (m Model) writeDebugReport() tea.Cmd {
	return func() tea.Msg {
		var b strings.Builder
		b.WriteString("# neomd debug report\n\n")
		b.WriteString(fmt.Sprintf("Version: %s\n", Version))
		b.WriteString(fmt.Sprintf("Time: %s\n", time.Now().Format(time.RFC3339)))
		b.WriteString(fmt.Sprintf("Config: %s\n\n", config.DefaultPath()))

		// Accounts
		b.WriteString("## Accounts\n\n")
		for i, a := range m.accounts {
			active := ""
			if i == m.accountI {
				active = " (active)"
			}
			if a.IMAPDisabled {
				active += " (imap disabled)"
			}
			b.WriteString(fmt.Sprintf("- **%s**%s\n", a.Name, active))
			b.WriteString(fmt.Sprintf("  - IMAP: `%s`\n", a.IMAP))
			b.WriteString(fmt.Sprintf("  - SMTP: `%s`\n", a.SMTP))
			b.WriteString(fmt.Sprintf("  - User: `%s`\n", maskEmail(a.User)))
			b.WriteString(fmt.Sprintf("  - From: `%s`\n", maskEmail(a.From)))
			hasPass := "set"
			if a.Password == "" {
				hasPass = "EMPTY"
			}
			b.WriteString(fmt.Sprintf("  - Password: %s\n", hasPass))
		}

		// Connection test
		b.WriteString("\n## IMAP Connection\n\n")
		for i, cli := range m.clients {
			name := "unknown"
			if i < len(m.accounts) {
				name = m.accounts[i].Name
			}
			if cli == nil {
				// imap_disabled accounts have a nil client by design (send-only).
				b.WriteString(fmt.Sprintf("- **%s** — IMAP disabled (send-only)\n", name))
				continue
			}
			b.WriteString(fmt.Sprintf("- **%s** → `%s`\n", name, cli.Addr()))
			if err := cli.Ping(nil); err != nil {
				b.WriteString(fmt.Sprintf("  - PING: FAILED — `%s`\n", err))
			} else {
				b.WriteString("  - PING: OK\n")
			}
		}

		// Folders
		b.WriteString("\n## Folder Mapping\n\n")
		f := m.cfg.Folders
		folders := [][2]string{
			{"Inbox", f.Inbox},
			{"Sent", f.Sent},
			{"Trash", f.Trash},
			{"Drafts", f.Drafts},
			{"ToScreen", f.ToScreen},
			{"Feed", f.Feed},
			{"PaperTrail", f.PaperTrail},
			{"ScreenedOut", f.ScreenedOut},
			{"Archive", f.Archive},
			{"Waiting", f.Waiting},
			{"Scheduled", f.Scheduled},
			{"Someday", f.Someday},
			{"Spam", f.Spam},
			{"Work", f.Work},
		}
		for _, kv := range folders {
			val := kv[1]
			if val == "" {
				val = "(not set)"
			}
			b.WriteString(fmt.Sprintf("- %s → `%s`\n", kv[0], val))
		}

		// Tab order
		b.WriteString(fmt.Sprintf("\nTab order: %s\n", strings.Join(m.folders, " → ")))
		b.WriteString(fmt.Sprintf("Active tab: %s (index %d)\n", m.folders[m.activeFolderI], m.activeFolderI))

		// Screener lists
		b.WriteString("\n## Screener Lists\n\n")
		sc := m.cfg.Screener
		lists := [][2]string{
			{"screened_in", sc.ScreenedIn},
			{"screened_out", sc.ScreenedOut},
			{"feed", sc.Feed},
			{"papertrail", sc.PaperTrail},
			{"spam", sc.Spam},
			{"notify", sc.Notify},
		}
		for _, kv := range lists {
			path := kv[1]
			if path == "" {
				b.WriteString(fmt.Sprintf("- %s: (not set)\n", kv[0]))
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				b.WriteString(fmt.Sprintf("- %s: `%s` — MISSING (%s)\n", kv[0], path, err))
			} else {
				b.WriteString(fmt.Sprintf("- %s: `%s` (%d bytes)\n", kv[0], path, info.Size()))
			}
		}

		// Notifications
		b.WriteString("\n## Notifications\n\n")
		nc := m.cfg.Notifications.Resolved()
		b.WriteString(fmt.Sprintf("- enabled: %v\n", nc.Enabled))
		b.WriteString(fmt.Sprintf("- command: `%s`\n", nc.Command))
		b.WriteString(fmt.Sprintf("- icon: `%s`\n", nc.Icon))
		b.WriteString(fmt.Sprintf("- expire_ms: %d\n", nc.ExpireMs))
		b.WriteString(fmt.Sprintf("- folders (allowlist): %s\n", strings.Join(nc.Folders, ", ")))
		statePath := config.NotifyStatePath()
		if data, err := os.ReadFile(statePath); err == nil {
			b.WriteString(fmt.Sprintf("- state file: `%s` → `%s`\n", statePath, strings.TrimSpace(string(data))))
		} else {
			b.WriteString(fmt.Sprintf("- state file: `%s` (not yet written)\n", statePath))
		}
		b.WriteString(fmt.Sprintf("- bg-poll folders (non-Inbox): %s\n", strings.Join(m.vipNotifyFolders(), ", ")))

		// UI config
		b.WriteString("\n## UI Config\n\n")
		b.WriteString(fmt.Sprintf("- inbox_count: %d\n", m.cfg.UI.InboxCount))
		b.WriteString(fmt.Sprintf("- theme: %s\n", m.cfg.UI.Theme))
		b.WriteString(fmt.Sprintf("- auto_screen_on_load: %v\n", m.cfg.UI.AutoScreen()))
		b.WriteString(fmt.Sprintf("- bg_sync_interval: %d min\n", m.cfg.UI.BgSyncInterval))

		// Current state
		b.WriteString("\n## Current State\n\n")
		b.WriteString(fmt.Sprintf("- Loaded emails: %d\n", len(m.emails)))
		b.WriteString(fmt.Sprintf("- Loading: %v\n", m.loading))
		b.WriteString(fmt.Sprintf("- View state: %d\n", m.state))
		b.WriteString(fmt.Sprintf("- Last status: %s\n", m.status))
		b.WriteString(fmt.Sprintf("- Is error: %v\n", m.isError))

		// Folder unseen counts
		b.WriteString("\n## Unseen Counts\n\n")
		if len(m.folderCounts) == 0 {
			b.WriteString("(none loaded yet)\n")
		}
		for folder, n := range m.folderCounts {
			b.WriteString(fmt.Sprintf("- %s: %d\n", folder, n))
		}

		// Write to file
		path := filepath.Join(neomdTempDir(), "debug.log")
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			return errMsg{fmt.Errorf("write debug report: %w", err)}
		}

		// Return as body to display in reader
		return bodyLoadedMsg{
			email: &imap.Email{Subject: "neomd debug report", From: "neomd", Folder: "debug"},
			body:  b.String(),
		}
	}
}

// pendingSendData holds a composed message waiting in the pre-send review screen.
type pendingSendData struct {
	to, cc, bcc, subject, body string
	// invalidHeaders holds malformed/unknown `# [neomd:...` lines from the
	// editor so pre-send flags them in red and `e` re-injects them for editing.
	invalidHeaders []editor.InvalidHeaderLine
	// invalidFrom holds an edited `# [neomd: from: ...]` value that matched no
	// configured account or [[senders]] alias; cleared on ctrl+f or editor fix.
	invalidFrom string
	// replyToUID/replyToFolder track the original email when this is a reply,
	// so we can set \Answered after sending. Zero means not a reply.
	replyToUID     uint32
	replyToFolder  string
	replyToAccount string
	// Threading headers for proper email conversation threading
	inReplyTo  string
	references string
}

// requeueRef points at a queued send-later message being replaced via E
// (continue draft). Zero value = no requeue in progress.
type requeueRef struct {
	uid     uint32
	folder  string
	account string
}

// requeueCleanupDoneMsg reports removal of the superseded original
// (previous draft version or queued send-later copy).
type requeueCleanupDoneMsg struct {
	folder string // folder the original was removed from
	err    error
}

// undoMove records one IMAP move so it can be reversed with u.
type undoMove struct {
	uid        uint32
	fromFolder string
	toFolder   string
}

// autoScreenMove is a planned (not yet executed) IMAP move.
type autoScreenMove struct {
	email *imap.Email
	dst   string
}

// screenMove is one MOVE of an auto-screen plan, captured by value.
type screenMove struct {
	uid uint32
	src string // the email's own folder; never assumed to be Inbox
	dst string
}

// autoScreenPlan copies (uid, dst) out of moves at command construction.
// The MOVEs run later on another goroutine; reading mv.email there would
// follow a pointer into a slice the UI may re-sort in place meanwhile
// (m.emails, a folderCache snapshot) and move the wrong message.
func autoScreenPlan(moves []autoScreenMove) []screenMove {
	plan := make([]screenMove, len(moves))
	for i, mv := range moves {
		plan[i] = screenMove{uid: mv.email.UID, src: mv.email.Folder, dst: mv.dst}
	}
	return plan
}

// removalKey names one row removed optimistically whose MOVE is still in
// flight: account + source folder + UID.
type removalKey struct {
	account string
	folder  string
	uid     uint32
}

// seenOp is one planned \Seen change, captured by value so the STORE
// goroutine never reads through a pointer into the list.
type seenOp struct {
	folder string
	uid    uint32
	seen   bool
}

// folderSnapshot is the last header list fetched for one account+folder.
type folderSnapshot struct {
	emails    []imap.Email
	fetchedAt time.Time
}

func cacheKey(account, folder string) string { return account + "\x00" + folder }

// pendingDomainAction queues a domain-level screener mutation awaiting y/n.
// entry is the storage form ("@ssp.sh"); action is "I" (approve) or "O" (block).
type pendingDomainAction struct {
	entry  string
	action string
}

// Model is the root bubbletea model.
type Model struct {
	cfg         *config.Config
	accounts    []config.AccountConfig // all configured accounts
	clients     []*imap.Client         // one IMAP client per account
	bgClients   []*imap.Client         // second connection per account for housekeeping (nil = share primary)
	accountI    int                    // index of the active account
	screener    *screener.Screener
	notifier    *notify.Notifier
	notifyState *notify.State

	// sendingLabel is the pre-send footer text while sending ("Sending…" or
	// "Scheduling…"); kept apart from m.status, which background messages
	// (errMsg, …) may overwrite mid-send.
	sendingLabel string

	state      viewState
	width      int
	height     int
	loading    bool
	sending    bool // true only while a pre-send send or send-later is in flight (isolated from m.loading)
	refreshing bool // background re-fetch of the visible folder in flight (header shows ↻)
	// Load more: j/d/ctrl+d on the last row fetches the next inbox_count
	// older emails of the folder (FetchMoreHeaders) and appends them.
	loadingMore    bool            // a load-more page fetch is in flight (status "Loading more…")
	folderWindow   map[string]int  // account+folder → rows loaded via load-more; refreshes keep that window
	folderComplete map[string]bool // account+folder → the server holds no more than the loaded rows

	// Bulk operation progress — shared pointer, written by goroutines, read by view.
	bulkProgress *bulkOp

	// Folder switcher
	folders       []string
	activeFolderI int
	offTabFolder  string // non-empty when viewing a folder not in the tab bar (e.g. "Spam", "Drafts")

	// Inbox
	inbox   list.Model
	emails  []imap.Email
	spinner spinner.Model

	folderCache map[string]folderSnapshot // last-seen list per account+folder; shown at once on switch with ↻ while re-fetching
	prefetched  bool                      // startup prefetch already scheduled
	// pendingRemoval holds rows removed optimistically whose MOVE has not
	// finished; fetch results landing meanwhile are filtered so a stale
	// refresh cannot resurface them. Released by batchDoneMsg/autoScreenDoneMsg.
	pendingRemoval map[removalKey]bool
	// pendingSeen holds the wanted \Seen state of rows toggled with n whose
	// STORE has not finished; fetch results landing meanwhile take this
	// state so a refresh cannot snap the flag back. Cleared by toggleSeenDoneMsg.
	pendingSeen map[removalKey]bool
	// pendingBatches counts optimistic MOVE runs still in flight; their undo
	// entry is pushed only on completion, so U waits until it is 0.
	pendingBatches int
	// skipAutoScreenOnce: the reload after a failed auto-screen MOVE must not
	// auto-screen again (a persistent NO would loop reload→screen→fail).
	skipAutoScreenOnce bool

	// Reader
	reader          viewport.Model
	openEmail       *imap.Email
	openBody        string            // markdown body used by the TUI reader
	openHTMLBody    string            // original HTML part; used by openInExternalViewer when available
	openWebURL      string            // canonical "view online" URL for ctrl+o (may be empty)
	openAttachments []imap.Attachment // attachments of the currently open email
	openLinks       []emailLink       // extracted links from the email body
	openSpyPixels   imap.SpyPixelInfo // spy pixels detected in the currently open email
	readerPending   string            // chord prefix in reader (space for link open)
	openRawHeaders  string            // raw RFC 5322 header block, fetched lazily by <space>h / <space>u
	headersMode     int               // reader viewport: 0 body, 1 curated headers, 2 full raw headers
	// Mark-as-read timer tracking
	markAsReadUID    uint32 // UID of email with pending mark-as-read timer
	markAsReadFolder string // folder of email with pending mark-as-read timer

	// Compose / pre-send
	compose        composeModel
	attachments    []string // files to attach to the next send (cleared after send)
	pendingSend    *pendingSendData
	presendFromI   int  // index into presendFroms() for the From field cycle
	pendingIsReply bool // true when the active editor session was launched as a reply (not forward/new)
	// requeue tracks the ORIGINAL queued send-later message when the compose
	// session was started from it via E (continue draft on a message with
	// X-Neomd-Send-At). Once the replacement is safely stored (schedule) or
	// sent, the original is moved to Trash so the daemon can't deliver both.
	// Cleared without cleanup whenever the session ends any other way
	// (abort/discard/error/new compose) — the original then stays valid.
	requeue requeueRef

	// AI handoff (pre-send `i`) — when active, shows a one-line input for the
	// instruction that gets substituted into [ai].args via {prompt}. Empty
	// input falls through to interactive mode (no substitution).
	aiPromptActive bool
	aiPromptInput  textinput.Model

	// Send-later time prompt on the pre-send screen (`l`).
	sendLaterActive bool
	sendLaterInput  textinput.Model

	// Reaction
	reactionEmail    *imap.Email // email being reacted to
	reactionSelected int         // selected emoji index (0-7)
	pendingReaction  bool        // true if we need to fetch body before entering reaction mode

	// IMAP keyword support probe (:tag-test / :tt) — state in keywordtest.go
	keywordTest keywordTestModel

	// Status / error
	status        string
	isError       bool
	startupNotice string

	// Auto-screen dry-run: populated by S, cleared by y/n
	pendingMoves []autoScreenMove

	// Marked emails for batch operations (UID → true)
	markedUIDs map[uint32]bool

	// Spy pixel tracking: "folder\x00uid" → true when email body contained tracking pixels.
	// Populated on body load, used to show ⊙ indicator in inbox list.
	// Keyed by folder+UID to avoid collisions across mailboxes (UIDs are only unique per folder).
	spyPixelKeys map[string]bool
	// spyScannedKeys tracks which emails have been scanned (positive or negative).
	// Used to skip already-scanned emails in :scan-spy-pixels.
	spyScannedKeys map[string]bool

	// contacts maps harvested email addresses to display names — used to match
	// name searches (sent mail carries bare addresses) and to decorate
	// outgoing To/Cc headers. Nil-safe: all Store methods accept a nil receiver.
	contacts *contacts.Store

	// merges holds user-defined merged threads (title → Message-IDs + optional
	// sender rule), persisted at cfg.MergesFile. Nil-safe.
	merges *merge.Store
	// pendingUnmerge is a merge title awaiting y/n before :unmerge dissolves it.
	pendingUnmerge string

	// Undo stack: each entry is a batch of moves that can be reversed with u.
	// Screener operations (I/O/F/P/$) are not undoable — they also modify .txt files.
	undoStack [][]undoMove

	// Forward/Reply: when true, bodyLoadedMsg launches the action instead of reader
	pendingForward  bool
	pendingReply    bool
	pendingReplyAll bool

	// bgSyncInProgress prevents concurrent background syncs from piling up
	bgSyncInProgress bool

	// Chord prefix: "g" or "M" while waiting for second key
	pendingKey string

	// prevState is the state to return to when closing the help overlay
	prevState viewState

	// helpSearch / helpScroll track the ? overlay state.
	helpSearch       string
	helpSearchActive bool
	helpScroll       int

	// Contacts picker (space c) state.
	contactsFilter       string
	contactsFilterActive bool
	contactsCursor       int

	// IMAP keyword tags (space t): picker state, optimistic-toggle overlay
	// and registry — tagsModel lives in tags.go next to its methods.
	tags tagsModel

	// Private per-email notes (space n): popup state, local store and the
	// sidecar folder — notesModel lives in notes.go next to its methods.
	notes notesModel

	// cmdMode / cmdText / cmdTabI implement vim-style ":" command line.
	cmdMode    bool
	cmdText    string
	cmdTabI    int      // cycle index for tab-completion
	cmdTabBase string   // text typed before tab-cycling started (for title completion)
	cmdHistory []string // up to 5 most-recent distinct commands (newest first)
	cmdHistI   int      // -1 = not browsing history; 0..n = history index

	// IMAP server-side search (ctrl+/)
	imapSearchActive  bool               // true while typing in the IMAP search prompt
	imapSearchText    string             // current IMAP search query
	imapSearchCancel  context.CancelFunc // non-nil while a space-/ search runs; esc/ctrl+c cancels
	imapSearchSeq     int                // bumped per launch/cancel; stale results are dropped
	imapSearchResults bool               // true when displaying IMAP search results (esc to clear)

	// filterActive / filterText implement our own inbox search.
	// We bypass bubbles/list's built-in filter because SetShowTitle(false)
	// hides the filter input. filterActive is true while the user is typing.
	filterActive bool
	filterText   string

	// showUnreadOnly filters the inbox to show only unread emails when true.
	// Toggled with 'Z'.
	showUnreadOnly bool

	// collapsedGroups holds the ToScreen recipient groups folded with za.
	// Session-only: every start shows all groups expanded.
	collapsedGroups map[string]bool

	// pendingResetUIDs holds ToScreen UIDs awaiting y/n confirmation before
	// being bulk-moved back to Inbox.
	pendingResetUIDs []uint32

	// pendingDomainOp holds an "@domain" screener entry (e.g. "@ssp.sh")
	// awaiting y/n confirmation, plus the action to execute ("I" approve,
	// "O" block). Set by the Di / Do reader chord; cleared on y, n, or any
	// other key.
	pendingDomainOp *pendingDomainAction

	// pendingDeleteAll holds UIDs + folder awaiting y/n before permanent deletion.
	pendingDeleteAll *deleteAllReadyMsg

	// pendingDiscard asks for y/n confirmation before dropping unsent compose state.
	pendingDiscard bool
	// reopenEditor marks a pendingDiscard prompt raised because the editor
	// exited without changes or with an empty body (editorDoneMsg); "n" then
	// reopens the editor on reopenRaw (the file as it was) instead of staying
	// on the compose form.
	reopenEditor bool
	reopenRaw    string

	// folderCounts holds unseen message counts for watched folder tabs.
	// Keys are tab labels: "Inbox", "PaperTrail", "Waiting", "Scheduled".
	folderCounts map[string]int

	// Sort state. sortField is one of "date", "from", "subject", "size".
	// sortReverse=true means newest/largest/Z-first (descending).
	// Default: date descending (newest first).
	sortField   string
	sortReverse bool

	// keys resolves pressed keys to actions per context ([keys.<context>]
	// overrides over the built-in defaults). Nil-safe paths treat a nil
	// map like an unbound key, but New() always installs a Keymap.
	keys *Keymap

	// mailto holds pre-filled compose fields from a mailto: URI.
	// When set, the TUI opens compose immediately after init.
	mailto     *MailtoParams
	mailtoBody string // body from mailto URI, consumed by launchEditorCmd
}

// New creates and initialises the TUI model.
func New(cfg *config.Config, clients []*imap.Client, sc *screener.Screener, mailto ...*MailtoParams) Model {
	// Theme is applied here so any in-memory rendering inside this constructor
	// already uses the user's chosen palette. Default name is "kanagawa" for
	// byte-for-byte parity with the pre-theme state when [ui].theme is unset.
	themeName := cfg.UI.Theme
	if themeName == "" || themeName == "dark" || themeName == "light" || themeName == "auto" {
		// Legacy [ui].theme values (pre-named-theme era) → kanagawa default.
		themeName = "kanagawa"
	}
	ApplyTheme(themeName, cfg.Theme)

	sp := spinner.New()
	sp.Spinner = spinner.Dot

	compose := newComposeModel()
	compose.knownAddrs = sc.AllAddresses()

	var mp *MailtoParams
	if len(mailto) > 0 {
		mp = mailto[0]
	}

	spyKeys, scannedKeys := loadSpyPixelCache()
	// Contacts: harvested cache + optional user-maintained [contacts] file
	// (simple addr,name lines or a Google Contacts CSV export).
	cs := contacts.Load(config.ContactsCachePath())
	notice := detectStartupNotice()
	if err := cs.MergeFile(cfg.Contacts.File); err != nil {
		notice = "[contacts] file: " + err.Error()
	}
	// Autocomplete matches contact names ("max muster" → Max Muster <max@…>),
	// not just screener-list addresses.
	compose.contacts = cs
	ms, err := merge.Load(cfg.MergesFile)
	if err != nil {
		notice = "merges.toml: " + err.Error()
	}
	// Tags (space t): registry load and chip styling live in tags.go —
	// newTagsModel also wires the package-level chip pipeline and returns
	// a startup notice when the registry or a colour value needs attention.
	tm, tagNotice := newTagsModel(cfg, colorBg, colorText)
	if tagNotice != "" {
		notice = tagNotice
	}
	// Notes (space n): local copy load and the snippet pipeline live in
	// notes.go (the same per-account key as tags).
	nm, noteNotice := newNotesModel(cfg)
	if noteNotice != "" {
		notice = noteNotice
	}
	// Keymap: [keys.<context>] overrides over the built-in defaults. A
	// validation error is non-fatal here (startup notice + pure defaults)
	// so a typo can never brick the client; the resolved table also feeds
	// the help overlay.
	km, keyErr := ResolveKeymap(keyOverrides(cfg))
	if keyErr != nil {
		notice = "keys: " + keyErr.Error()
		km = DefaultKeymap()
	}
	m := Model{
		cfg:         cfg,
		accounts:    cfg.ActiveAccounts(),
		clients:     clients,
		screener:    sc,
		notifier:    notify.New(cfg.Notifications),
		notifyState: notify.LoadState(config.NotifyStatePath()),
		state:       stateInbox,
		loading:     true,
		folders:     cfg.Folders.TabLabels(),
		cmdHistory:  loadCmdHistory(config.HistoryPath()),
		cmdHistI:    -1,
		// Note: Spam is intentionally excluded from tabs — use :go-spam to visit.
		compose:        compose,
		spinner:        sp,
		markedUIDs:     make(map[uint32]bool),
		spyPixelKeys:   spyKeys,
		spyScannedKeys: scannedKeys,
		contacts:       cs,
		merges:         ms,
		tags:           tm,
		notes:          nm,
		startupNotice:  notice,
		sortField:      "date",
		sortReverse:     true, // newest first
		keys:            km,
		mailto:         mp,
	}
	setTagAccount(m.activeAccountKey()) // chips/picker registry follows the active account
	return m
}

// tokenSourceFor returns the OAuth2 token source for the account with the
// given name, or nil if the account uses plain password authentication or
// is configured as send-only (imap_disabled — its client is nil because
// neomd never opened an IMAP connection).
func (m Model) tokenSourceFor(accountName string) func() (string, error) {
	for i, acc := range m.accounts {
		if acc.Name == accountName && i < len(m.clients) && m.clients[i] != nil {
			return m.clients[i].TokenSource()
		}
	}
	return nil
}

// activeAccount returns the currently selected AccountConfig.
func (m Model) activeAccount() config.AccountConfig {
	if m.accountI < len(m.accounts) {
		return m.accounts[m.accountI]
	}
	return m.accounts[0]
}

// activeAccountName is activeAccount().Name, or "" when no account is
// configured (folder cache key; "" in emailsLoadedMsg means "active").
func (m Model) activeAccountName() string {
	if len(m.accounts) == 0 {
		return ""
	}
	return m.activeAccount().Name
}

// presendFroms returns all available From addresses: all accounts first (in
// config order), then any [[senders]] aliases. This lets the user cycle to any
// account's From address regardless of which account is currently active.
func (m Model) presendFroms() []string {
	froms := make([]string, 0, len(m.accounts)+len(m.cfg.Senders))
	for _, a := range m.accounts {
		froms = append(froms, a.From)
	}
	for _, s := range m.cfg.Senders {
		froms = append(froms, s.From)
	}
	return froms
}

// defaultFromIndex returns the presendFroms() index to use for new composes
// and no-match replies. If cfg.DefaultFrom is set and matches a configured
// account or sender, that index is used; otherwise falls back to 0 (the
// first account), preserving behavior for configs without default_from.
func (m Model) defaultFromIndex() int {
	if m.cfg == nil || m.cfg.DefaultFrom == "" {
		return 0
	}
	if idx := m.matchFromAddress(m.cfg.DefaultFrom); idx >= 0 {
		return idx
	}
	return 0
}

// presendFrom returns the currently selected From address.
func (m Model) presendFrom() string {
	froms := m.presendFroms()
	if m.presendFromI < len(froms) {
		return froms[m.presendFromI]
	}
	return froms[0]
}

// presendSMTPAccount returns the AccountConfig whose SMTP credentials to use
// for the currently selected From address.
//   - If presendFromI points to an account, that account's SMTP is used directly.
//   - If it points to a [[senders]] entry with an account name, that account's SMTP is used.
//   - Otherwise falls back to the active account.
func (m Model) presendSMTPAccount() config.AccountConfig {
	if m.presendFromI < len(m.accounts) {
		return m.accounts[m.presendFromI]
	}
	senderIdx := m.presendFromI - len(m.accounts)
	if senderIdx < len(m.cfg.Senders) {
		s := m.cfg.Senders[senderIdx]
		if s.Account != "" {
			for _, a := range m.accounts {
				if strings.EqualFold(a.Name, s.Account) {
					return a
				}
			}
		}
	}
	return m.activeAccount()
}

func (m Model) imapCliForAccount(accountName string) *imap.Client {
	for i, a := range m.accounts {
		if strings.EqualFold(a.Name, accountName) && i < len(m.clients) && m.clients[i] != nil {
			return m.clients[i]
		}
	}
	// Account not found, or its client is nil because imap_disabled — fall
	// back to whatever imapCli / primaryIMAPClient resolves to.
	return m.imapCli()
}

func (m Model) primaryIMAPClient() *imap.Client {
	// Pick the first non-nil client — accounts with imap_disabled = true
	// have a nil entry by design, so we cannot blindly use index 0.
	for _, c := range m.clients {
		if c != nil {
			return c
		}
	}
	return nil
}

func (m Model) sentDraftsIMAPClient() *imap.Client {
	if m.cfg != nil && m.cfg.StoreSentDraftsInSendingAccount {
		return m.imapCliForAccount(m.presendSMTPAccount().Name)
	}
	return m.primaryIMAPClient()
}

func (m Model) presendIMAPClient() *imap.Client {
	return m.sentDraftsIMAPClient()
}

// applyEditedFrom selects the configured identity matching from. Returns ""
// when from is empty (keep current selection) or matches a configured account
// or [[senders]] alias; returns the unrecognized from string otherwise so
// pre-send can flag it in red instead of silently sending from another account.
func (m *Model) applyEditedFrom(from string) string {
	from = strings.TrimSpace(from)
	if from == "" {
		return ""
	}
	if idx := m.matchFromAddress(from); idx >= 0 {
		m.presendFromI = idx
		return ""
	}
	return from
}

// sendKey returns the configured pre-send send key (default "enter").
func (m Model) sendKey() string {
	if m.cfg == nil {
		return "enter"
	}
	return m.cfg.UI.SendKeyOrDefault()
}

// presendPrelude builds the editor header block for re-opening an existing
// pendingSend (e / s / i), preserving any invalid From or malformed header
// lines so the user can fix them in $EDITOR without losing text.
func (m Model) presendPrelude(ps *pendingSendData) string {
	from := m.presendFrom()
	if ps.invalidFrom != "" {
		from = ps.invalidFrom
	}
	prelude := editor.Prelude(ps.to, ps.cc, ps.bcc, from, ps.subject, "")
	prelude = injectInvalidHeadersIntoPrelude(prelude, ps.invalidHeaders)
	return injectAttachmentsIntoPrelude(prelude, m.attachments)
}

// imapCli returns the IMAP client for the active account, falling back to
// the first non-nil client if the active account is imap_disabled.
func (m Model) imapCli() *imap.Client {
	if m.accountI < len(m.clients) && m.clients[m.accountI] != nil {
		return m.clients[m.accountI]
	}
	return m.primaryIMAPClient()
}

// bgImapCli returns the background IMAP connection for the active account,
// used for housekeeping that must never delay a user action (tab counts,
// 5-minute sync, spy scan, prefetch). Falls back to imapCli() when no
// background client exists, so every nil-client rule keeps holding.
func (m Model) bgImapCli() *imap.Client {
	if m.accountI < len(m.bgClients) && m.bgClients[m.accountI] != nil {
		return m.bgClients[m.accountI]
	}
	return m.imapCli()
}

// WithBackgroundClients attaches one background IMAP client per account
// (same order as clients; nil entries allowed).
func (m Model) WithBackgroundClients(bg []*imap.Client) Model {
	m.bgClients = bg
	return m
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.spinner.Tick,
		m.fetchFolderCmd(m.activeFolder()),
		m.scheduleBgSync(),
		m.checkOverdueScheduledCmd(),
		m.fetchNotesCmd(),
	}
	if config.IsFirstRun() {
		cmds = append(cmds, m.ensureFoldersCmd())
	}
	return tea.Batch(cmds...)
}

// overdueScheduledMsg reports send-later messages whose delivery time passed
// more than overdueGrace ago without the daemon picking them up.
type overdueScheduledMsg struct{ count int }

// overdueGrace absorbs the daemon's normal sync cadence (default 5 min) so a
// message due 2 minutes ago is not a false alarm.
const overdueGrace = 10 * time.Minute

// countOverdueScheduled counts queued send-later messages (SendAt set) whose
// delivery time lies more than overdueGrace in the past — including claimed
// (\Flagged) leftovers, which are equally undelivered.
func countOverdueScheduled(emails []imap.Email, now time.Time) int {
	n := 0
	for _, e := range emails {
		if !e.SendAt.IsZero() && now.After(e.SendAt.Add(overdueGrace)) {
			n++
		}
	}
	return n
}

// checkOverdueScheduledCmd is the send-later watchdog: the TUI cannot rely on
// the headless daemon to report its own absence, so on startup and on every
// background sync it scans the Scheduled folder for overdue queued messages
// and warns loudly — a down daemon must never silently swallow an important
// email. Fetch errors are silent (network hiccups resolve on the next tick).
func (m Model) checkOverdueScheduledCmd() tea.Cmd {
	cli := m.sentDraftsIMAPClient()
	if cli == m.imapCli() {
		cli = m.bgImapCli()
	}
	folder := m.cfg.Folders.Scheduled
	return func() tea.Msg {
		if cli == nil || folder == "" {
			return overdueScheduledMsg{}
		}
		emails, err := cli.FetchHeaders(nil, folder, 0)
		if err != nil {
			return overdueScheduledMsg{}
		}
		return overdueScheduledMsg{count: countOverdueScheduled(emails, time.Now())}
	}
}

// activeFolder maps the active tab label to an IMAP mailbox name.
func (m Model) activeFolder() string {
	switch m.offTabFolder {
	case "Drafts":
		return m.cfg.Folders.Drafts
	case "Spam":
		return m.cfg.Folders.Spam
	}
	switch m.folders[m.activeFolderI] {
	case "ToScreen":
		return m.cfg.Folders.ToScreen
	case "Feed":
		return m.cfg.Folders.Feed
	case "PaperTrail":
		return m.cfg.Folders.PaperTrail
	case "Sent":
		return m.cfg.Folders.Sent
	case "Trash":
		return m.cfg.Folders.Trash
	case "Drafts":
		return m.cfg.Folders.Drafts
	case "Archive":
		return m.cfg.Folders.Archive
	case "Waiting":
		return m.cfg.Folders.Waiting
	case "Scheduled":
		return m.cfg.Folders.Scheduled
	case "Someday":
		return m.cfg.Folders.Someday
	case "ScreenedOut":
		return m.cfg.Folders.ScreenedOut
	case "Spam":
		return m.cfg.Folders.Spam
	case "Work":
		return m.cfg.Folders.Work
	default:
		return m.cfg.Folders.Inbox
	}
}

// ── Commands ─────────────────────────────────────────────────────────────

// fetchFolderMsgFor is the result shell of fetchFolderCmd: folder and
// account are captured when the command is built, not when it returns.
func (m Model) fetchFolderMsgFor(folder string) emailsLoadedMsg {
	return emailsLoadedMsg{folder: folder, account: m.activeAccountName()}
}

func (m Model) fetchFolderCmd(folder string) tea.Cmd {
	res := m.fetchFolderMsgFor(folder)
	n := m.windowFor(folder)
	return func() tea.Msg {
		emails, err := m.imapCli().FetchHeaders(nil, folder, n)
		if err != nil {
			return folderErrMsg{folder: res.folder, account: res.account, err: err}
		}
		res.emails = emails
		return res
	}
}

// windowFor is the number of headers to fetch for folder: inbox_count, or
// more once load-more extended that folder's list, so a refresh (R, ↻, tab
// switch) does not collapse it back. 0 keeps inbox_count = 0 (fetch all).
func (m Model) windowFor(folder string) int {
	if m.cfg == nil || m.cfg.UI.InboxCount <= 0 {
		return 0
	}
	n := m.cfg.UI.InboxCount
	if w := m.folderWindow[cacheKey(m.activeAccountName(), folder)]; w > n {
		return w
	}
	return n
}

// loadMoreIfAtBottom starts a load-more fetch when the cursor sits on the
// last row of a tab folder that may hold more than the loaded rows. Returns
// nil when nothing is to do (middle of the list, fetch in flight, folder
// complete, synthetic view, inbox_count = 0).
func (m *Model) loadMoreIfAtBottom() tea.Cmd {
	if m.cfg == nil || m.cfg.UI.InboxCount <= 0 || m.loadingMore || m.loading || m.inSyntheticView() {
		return nil
	}
	if len(m.inbox.Items()) == 0 || m.inbox.Index() != len(m.inbox.Items())-1 {
		return nil
	}
	folder := m.activeFolder()
	if m.folderComplete[cacheKey(m.activeAccountName(), folder)] {
		return nil
	}
	m.loadingMore = true
	m.status = "Loading more…"
	m.isError = false
	return m.loadMoreCmd(folder, m.cfg.UI.InboxCount)
}

// loadMoreCmd fetches the next n most recently received emails of folder
// that are not in the list yet (loaded UIDs captured by value now).
func (m Model) loadMoreCmd(folder string, n int) tea.Cmd {
	loaded := make(map[uint32]bool, len(m.emails))
	for _, e := range m.emails {
		loaded[e.UID] = true
	}
	account := m.activeAccountName()
	return func() tea.Msg {
		emails, err := m.imapCli().FetchMoreHeaders(nil, folder, n, loaded)
		return moreEmailsLoadedMsg{folder: folder, account: account, emails: emails, err: err}
	}
}

func (m Model) fetchBodyCmd(e *imap.Email) tea.Cmd {
	return func() tea.Msg {
		// Large multipart/mixed mail fetches its text tree only; big
		// attachments come back as metadata and are downloaded on 1–9.
		body, rawHTML, webURL, attachments, references, spyPixels, err := m.imapCli().FetchBodyOf(nil, e.Folder, e.UID, e.Size, e.BodyStructure)
		if err != nil {
			return errMsg{err}
		}
		return bodyLoadedMsg{email: e, body: body, rawHTML: rawHTML, webURL: webURL, attachments: attachments, references: references, spyPixels: spyPixels}
	}
}

// attachmentOnServer reports an attachment the lazy body fetch left on the
// server: it must be downloaded with fetchAttachmentCmd before use.
func attachmentOnServer(a imap.Attachment) bool {
	return a.Data == nil && len(a.Part) > 0
}

// fetchAttachmentCmd downloads attachment idx of the open email and reports
// attachmentFetchedMsg with the action to continue (then).
func (m Model) fetchAttachmentCmd(idx int, then string) tea.Cmd {
	if m.openEmail == nil || idx < 0 || idx >= len(m.openAttachments) {
		return nil
	}
	cli := m.imapCli()
	account := m.activeAccountName()
	folder, uid, part := m.openEmail.Folder, m.openEmail.UID, m.openAttachments[idx].Part
	return func() tea.Msg {
		if cli == nil {
			return attachmentFetchedMsg{account: account, folder: folder, uid: uid, idx: idx, then: then, err: fmt.Errorf("no IMAP connection")}
		}
		data, err := cli.FetchPart(nil, folder, uid, part)
		return attachmentFetchedMsg{account: account, folder: folder, uid: uid, idx: idx, data: data, err: err, then: then}
	}
}

// downloadingStatus is the status line shown while a lazy attachment loads.
func downloadingStatus(a imap.Attachment) string {
	if s := attachSize(a.Size); s != "" {
		return fmt.Sprintf("Downloading %s (%s)…", a.Filename, s)
	}
	return fmt.Sprintf("Downloading %s…", a.Filename)
}

func (m Model) sendEmailCmd(smtpAcct config.AccountConfig, from, to, cc, bcc, subject, body string, attachments []string, includeHTMLSig bool, replyToUID uint32, replyToFolder, replyToAccount, inReplyTo, references string) tea.Cmd {
	h, p := splitAddr(smtpAcct.SMTP)
	cfg := smtp.Config{
		Host:        h,
		Port:        p,
		User:        smtpAcct.User,
		Password:    smtpAcct.Password,
		From:        from,
		STARTTLS:    smtpAcct.STARTTLS,
		TLSCertFile: smtpAcct.TLSCertFile,
		TokenSource: m.tokenSourceFor(smtpAcct.Name),
	}
	cli := m.sentDraftsIMAPClient()
	sentFolder := m.cfg.Folders.Sent
	replyCli := m.imapCliForAccount(replyToAccount)
	htmlSignature := ""
	if includeHTMLSig {
		htmlSignature = m.cfg.Signature(smtpAcct).HTML
	}
	// Decorate bare To/Cc addresses with known contact names — headers only.
	// collectRcptTo below keeps using the raw comma-separated fields, and Bcc
	// stays undecorated (it never appears in headers).
	hdrTo := m.contacts.Decorate(to)
	hdrCC := m.contacts.Decorate(cc)
	return func() tea.Msg {
		// Build raw MIME once — reused for both SMTP delivery and Sent copy.
		// BCC is intentionally excluded from headers but included in RCPT TO.
		raw, err := smtp.BuildMessageWithThreading(from, hdrTo, hdrCC, subject, body, attachments, htmlSignature, inReplyTo, references)
		if err != nil {
			return sendDoneMsg{err: fmt.Errorf("build message: %w", err)}
		}
		toAddrs := collectRcptTo(to, cc, bcc)
		if err := smtp.SendRaw(cfg, toAddrs, raw); err != nil {
			return sendDoneMsg{err: err}
		}
		// Save copy to Sent; non-fatal if it fails, but warn user.
		// cli can be nil when every configured account has imap_disabled = true
		// (send-only setups) — in that case there is no IMAP target for the
		// Sent copy, so we skip silently.
		// Include Bcc only in the Sent archive copy (never in raw sent via SMTP)
		// so the sender can see who was BCC'd when viewing the sent email.
		if cli != nil {
			sentRaw := smtp.WithBCCHeader(raw, bcc)
			if saveErr := cli.SaveSent(nil, sentFolder, sentRaw); saveErr != nil {
				return sendDoneMsg{warning: "Sent, but failed to save to Sent folder: " + saveErr.Error(), replyToUID: replyToUID, replyToFolder: replyToFolder}
			}
		}
		// Mark original email as \Answered (non-fatal).
		if replyToUID > 0 && replyToFolder != "" && replyCli != nil {
			_ = replyCli.MarkAnswered(nil, replyToFolder, replyToUID)
		}
		return sendDoneMsg{replyToUID: replyToUID, replyToFolder: replyToFolder}
	}
}

// scheduleSendCmd builds the message exactly like sendEmailCmd, injects the
// send-later headers (X-Neomd-Send-At + full RCPT list), and APPENDs it to the
// Scheduled folder. Delivery happens in the headless daemon (`neomd
// --headless`) — see internal/schedule. Reply \Answered marking is skipped:
// the TUI may be long gone when the message actually goes out.
func (m Model) scheduleSendCmd(smtpAcct config.AccountConfig, from, to, cc, bcc, subject, body string, attachments []string, includeHTMLSig bool, inReplyTo, references string, sendAt time.Time) tea.Cmd {
	cli := m.presendIMAPClient()
	folder := m.cfg.Folders.Scheduled
	htmlSignature := ""
	if includeHTMLSig {
		htmlSignature = m.cfg.Signature(smtpAcct).HTML
	}
	hdrTo := m.contacts.Decorate(to)
	hdrCC := m.contacts.Decorate(cc)
	return func() tea.Msg {
		if cli == nil {
			return scheduleDoneMsg{err: fmt.Errorf("no IMAP-enabled account available to store the scheduled message")}
		}
		raw, err := smtp.BuildMessageWithThreading(from, hdrTo, hdrCC, subject, body, attachments, htmlSignature, inReplyTo, references)
		if err != nil {
			return scheduleDoneMsg{err: fmt.Errorf("build message: %w", err)}
		}
		queued := schedule.Inject(raw, sendAt, collectRcptTo(to, cc, bcc))
		if err := cli.SaveSent(nil, folder, queued); err != nil {
			return scheduleDoneMsg{err: err}
		}
		return scheduleDoneMsg{at: sendAt}
	}
}

// listmonkTriggers converts config triggers to listmonk.Trigger slice.
func (m Model) listmonkTriggers() []listmonk.Trigger {
	triggers := make([]listmonk.Trigger, len(m.cfg.Listmonk.Triggers))
	for i, t := range m.cfg.Listmonk.Triggers {
		triggers[i] = listmonk.Trigger{Address: t.Address, ListIDs: t.ListIDs, TemplateID: t.TemplateID}
	}
	return triggers
}

func (m Model) sendListmonkCmd(subject, markdownBody string, listIDs []int, templateID int) tea.Cmd {
	cfg := m.cfg.Listmonk
	delay := time.Duration(cfg.DelayMinutes) * time.Minute
	if delay == 0 {
		delay = 30 * time.Minute
	}
	return func() tea.Msg {
		client := listmonk.NewClient(listmonk.Config{
			URL:      cfg.URL,
			APIUser:  cfg.APIUser,
			APIToken: cfg.APIToken,
		})
		campaignID, err := client.CreateAndSchedule(subject, markdownBody, listIDs, templateID, delay)
		if err != nil {
			return sendDoneMsg{err: fmt.Errorf("listmonk: %w", err)}
		}
		mins := cfg.DelayMinutes
		if mins == 0 {
			mins = 30
		}
		return sendDoneMsg{info: fmt.Sprintf("Campaign #%d scheduled via Listmonk (sends in %d min)", campaignID, mins)}
	}
}

func (m Model) sendReaction(emojiIndex int) (tea.Model, tea.Cmd) {
	if m.reactionEmail == nil || emojiIndex < 0 || emojiIndex >= len(defaultReactions) {
		return m, nil
	}

	emoji := defaultReactions[emojiIndex]
	e := m.reactionEmail

	// Determine recipient (Reply-To takes precedence over From)
	to := e.ReplyTo
	if to == "" {
		to = e.From
	}

	// Build subject with "Re:" prefix
	subject := e.Subject
	low := strings.ToLower(subject)
	if !strings.HasPrefix(low, "re:") && !strings.HasPrefix(low, "aw:") &&
		!strings.HasPrefix(low, "sv:") && !strings.HasPrefix(low, "vs:") {
		subject = "Re: " + subject
	}

	// Extract sender name for footer
	from := m.presendFrom()
	fromName := extractName(from)
	if fromName == "" {
		fromName = extractEmailAddr(from)
	}

	// Build reaction body in markdown (used for both text/plain and text/html parts, same as regular replies)
	bodyMarkdown := editor.ReactionBody(emoji.emoji, fromName, e.From, e.Date.Local(), m.openBody)

	// Get SMTP account matching the selected From. presendFromI is pre-set by
	// matchFromIndex in enterReactionMode based on which of our addresses
	// received the email, so this resolves to the correct account/alias SMTP.
	smtpAcct := m.presendSMTPAccount()

	// Reset state before sending
	m.state = m.prevState
	m.loading = true
	m.status = fmt.Sprintf("Sending %s...", emoji.emoji)
	m.reactionEmail = nil

	return m, tea.Batch(
		m.spinner.Tick,
		m.sendReactionCmd(smtpAcct, from, to, subject, bodyMarkdown, e),
	)
}

func (m Model) sendReactionCmd(smtpAcct config.AccountConfig, from, to, subject, bodyMarkdown string, originalEmail *imap.Email) tea.Cmd {
	h, p := splitAddr(smtpAcct.SMTP)
	cfg := smtp.Config{
		Host:        h,
		Port:        p,
		User:        smtpAcct.User,
		Password:    smtpAcct.Password,
		From:        from,
		STARTTLS:    smtpAcct.STARTTLS,
		TLSCertFile: smtpAcct.TLSCertFile,
		TokenSource: m.tokenSourceFor(smtpAcct.Name),
	}
	cli := m.sentDraftsIMAPClient()
	sentFolder := m.cfg.Folders.Sent
	replyCli := m.imapCli()

	return func() tea.Msg {
		// Build References chain: use existing References or fall back to InReplyTo
		references := originalEmail.References
		if references == "" && originalEmail.InReplyTo != "" {
			references = originalEmail.InReplyTo
		}

		// Build reaction message with threading headers
		// markdown used for both text/plain and text/html parts (same as regular replies)
		raw, err := smtp.BuildReactionMessage(
			from, to, "", subject,
			bodyMarkdown,
			originalEmail.MessageID,
			references,
		)
		if err != nil {
			return sendDoneMsg{err: fmt.Errorf("build reaction: %w", err), isReaction: true}
		}

		// Send via SMTP
		toAddrs := []string{extractEmailAddr(to)}
		if err := smtp.SendRaw(cfg, toAddrs, raw); err != nil {
			return sendDoneMsg{err: err, isReaction: true}
		}

		// Save copy to Sent folder (non-fatal if it fails)
		if saveErr := cli.SaveSent(nil, sentFolder, raw); saveErr != nil {
			return sendDoneMsg{
				warning:       "Sent, but failed to save to Sent folder: " + saveErr.Error(),
				replyToUID:    originalEmail.UID,
				replyToFolder: originalEmail.Folder,
				isReaction:    true,
			}
		}

		// Mark original email as \Answered (non-fatal)
		if originalEmail.UID > 0 && originalEmail.Folder != "" {
			_ = replyCli.MarkAnswered(nil, originalEmail.Folder, originalEmail.UID)
		}

		return sendDoneMsg{replyToUID: originalEmail.UID, replyToFolder: originalEmail.Folder, isReaction: true}
	}
}

// collectRcptTo returns deduplicated bare email addresses for SMTP RCPT TO.
func collectRcptTo(to, cc, bcc string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, field := range []string{to, cc, bcc} {
		for _, addr := range strings.Split(field, ",") {
			if a := extractEmailAddr(strings.TrimSpace(addr)); a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// toggleSeenCmd flips the \Seen flag on an email and updates local state.
// toggleSeenCmd runs the STOREs for ops in order on the primary connection.
// The list was already flipped optimistically; the done message only
// releases pendingSeen and reverts whatever did not reach the server.
func (m Model) toggleSeenCmd(ops []seenOp) tea.Cmd {
	cli := m.imapCli()
	account := m.activeAccountName()
	return func() tea.Msg {
		for i, o := range ops {
			var err error
			if o.seen {
				err = cli.MarkSeen(nil, o.folder, o.uid)
			} else {
				err = cli.MarkUnseen(nil, o.folder, o.uid)
			}
			if err != nil {
				return toggleSeenDoneMsg{account: account, ops: ops, done: i, err: err}
			}
		}
		return toggleSeenDoneMsg{account: account, ops: ops, done: len(ops)}
	}
}

// setSeenLocal sets the \Seen flag of folder/uid in the visible list and in
// the active account's cached snapshot of that folder (set, not toggle, so
// it is safe when the two alias the same array).
func (m *Model) setSeenLocal(folder string, uid uint32, seen bool) {
	for i := range m.emails {
		if m.emails[i].UID == uid && m.emails[i].Folder == folder {
			m.emails[i].Seen = seen
		}
	}
	if snap, ok := m.folderCache[cacheKey(m.activeAccountName(), folder)]; ok {
		for i := range snap.emails {
			if snap.emails[i].UID == uid && snap.emails[i].Folder == folder {
				snap.emails[i].Seen = seen
			}
		}
	}
}

// setAnsweredLocal sets \Answered on folder+uid in m.emails and in that
// folder's cache snapshot (a local mirror of the server STORE). An empty
// folder matches by UID only.
func (m *Model) setAnsweredLocal(folder string, uid uint32) {
	match := func(e imap.Email) bool { return e.UID == uid && (folder == "" || e.Folder == folder) }
	for i := range m.emails {
		if match(m.emails[i]) {
			m.emails[i].Answered = true
		}
	}
	if snap, ok := m.folderCache[cacheKey(m.activeAccountName(), folder)]; ok {
		for i := range snap.emails {
			if match(snap.emails[i]) {
				snap.emails[i].Answered = true
			}
		}
	}
}

// moveEmailCmd moves a single email to dst without updating screener lists.
func (m Model) moveEmailCmd(e *imap.Email, dst string) tea.Cmd {
	src := e.Folder
	uid := e.UID
	return func() tea.Msg {
		destUID, err := m.imapCli().MoveMessage(nil, src, uid, dst)
		return moveDoneMsg{err: err, undo: []undoMove{{uid: destUID, fromFolder: src, toFolder: dst}}}
	}
}

// targetEmails returns marked emails if any are marked, otherwise just the cursor email.
func (m Model) targetEmails() []imap.Email {
	if len(m.markedUIDs) > 0 {
		var out []imap.Email
		for _, e := range m.emails {
			if m.markedUIDs[e.UID] {
				out = append(out, e)
			}
		}
		return out
	}
	if it, ok := selectedItem(m.inbox); ok && it.merge != nil {
		return append([]imap.Email(nil), it.merge.members...)
	}
	if e := selectedEmail(m.inbox); e != nil {
		return []imap.Email{*e}
	}
	return nil
}

// applySenderRules adds every email whose sender matches a merge's sender
// rule to that merge (by Message-ID) and persists the store when anything
// changed. Returns the number of emails added.
func (m *Model) applySenderRules(emails []imap.Email) int {
	if m.merges == nil {
		return 0
	}
	added := 0
	for _, e := range emails {
		if e.MessageID == "" {
			continue
		}
		if _, already := m.merges.TitleOf(e.MessageID); already {
			continue
		}
		// Hand-removed from a rule-bearing merge (:unmerge inside the merge
		// view) — the rule must not silently pull it back in.
		if m.merges.IsExcluded(e.MessageID) {
			continue
		}
		if title, ok := m.merges.MatchSender(e.From); ok {
			added += m.merges.Add(title, e.MessageID)
		}
	}
	if added > 0 {
		store := m.merges
		safeGo(func() { _ = store.Save() })
	}
	return added
}

// inMergeView reports whether the list currently shows an opened merge.
func (m Model) inMergeView() bool {
	return strings.HasPrefix(m.offTabFolder, "Merged: ")
}

func normalizedSender(from string) string {
	return strings.ToLower(extractEmailAddr(from))
}

func writeAttachmentsTemp(files []imap.Attachment) ([]string, error) {
	// Each attachment keeps its original filename inside a fresh unique
	// directory — the sent filename is derived from the path's basename, so a
	// mangled temp name would be sent as-is (e.g. "draft-Offer.pdf-718599635").
	dir, err := os.MkdirTemp(neomdTempDir(), "draft-attachments-*")
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	used := make(map[string]bool)
	for _, a := range files {
		if attachmentOnServer(a) {
			os.RemoveAll(dir)
			return nil, fmt.Errorf("attachment %q not downloaded", a.Filename)
		}
		base := filepath.Base(a.Filename)
		if base == "" || base == "." || base == ".." || base == "/" || strings.ContainsRune(base, os.PathSeparator) {
			base = "attachment"
		}
		name := base
		for n := 2; used[name]; n++ {
			ext := filepath.Ext(base)
			name = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(base, ext), n, ext)
		}
		used[name] = true
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, a.Data, 0o600); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// harvestContacts records "Name <addr>" pairs from loaded headers and
// persists them in the background. The names later match searches and
// decorate outgoing To/Cc headers (see the contacts package).
func (m *Model) harvestContacts(emails []imap.Email) {
	if m.contacts == nil {
		return
	}
	for _, e := range emails {
		m.contacts.HarvestField(e.From)
		m.contacts.HarvestField(e.To)
		m.contacts.HarvestField(e.CC)
	}
	cs := m.contacts
	safeGo(func() { _ = cs.SaveIfDirty() })
}

// harvestTypedRecipients records "Name <addr>" pairs the user typed into
// To/Cc/Bcc at send/schedule time, so a manually written name (e.g. from
// autocomplete or typed once by hand) persists in the contacts cache without
// waiting for that person to email back. Bare addresses carry no name and are
// skipped by HarvestField. The cache is local-only, so Bcc names never leave
// the machine.
func (m *Model) harvestTypedRecipients(fields ...string) {
	if m.contacts == nil {
		return
	}
	for _, f := range fields {
		m.contacts.HarvestField(f)
	}
	cs := m.contacts
	safeGo(func() { _ = cs.SaveIfDirty() })
}

// contactNamesFor returns the known display names (lower-cased) for every
// address in the given header fields, for inclusion in the local filter
// haystack — sent mail often carries bare addresses without the name.
func (m Model) contactNamesFor(fields ...string) string {
	if m.contacts == nil {
		return ""
	}
	var b strings.Builder
	for _, f := range fields {
		for _, addr := range imap.SplitAddrs(f) {
			n := m.contacts.Name(addr)
			if n == "" {
				n = contacts.DeriveName(addr) // first.last@ → "First Last"
			}
			if n != "" {
				b.WriteString(" ")
				b.WriteString(strings.ToLower(n))
			}
		}
	}
	return b.String()
}

// validateScreenerSafety wraps the shared screener validation logic.
// screenInboxOnlyStatus is shown when S / :screen are used anywhere but the
// plain Inbox tab.
const screenInboxOnlyStatus = "screen runs on the Inbox tab only"

// onPlainInboxTab reports the Inbox tab with no Search/Thread/Everything/…
// view on top: the only place where every loaded row is an Inbox message,
// so S / :screen can classify and MOVE them.
func (m Model) onPlainInboxTab() bool {
	return m.offTabFolder == "" && m.activeFolder() == m.cfg.Folders.Inbox
}

func (m Model) validateScreenerSafety() error {
	return screener.ValidateScreenerSafety(m.cfg.Folders)
}

func (m Model) inboxPageStep() int {
	if m.height <= 8 {
		return 10
	}
	return m.height - 6
}

// inboxPageUp moves the inbox cursor up one page (u / ctrl+u).
func (m Model) inboxPageUp() (tea.Model, tea.Cmd) {
	prev := m.inbox.Index() - m.inboxPageStep()
	if prev < 0 {
		prev = 0
	}
	m.inbox.Select(prev)
	return m, nil
}

func (m Model) hasComposeDraft() bool {
	if m.pendingSend != nil {
		if strings.TrimSpace(m.pendingSend.to) != "" ||
			strings.TrimSpace(m.pendingSend.cc) != "" ||
			strings.TrimSpace(m.pendingSend.bcc) != "" ||
			strings.TrimSpace(m.pendingSend.subject) != "" ||
			strings.TrimSpace(m.pendingSend.body) != "" {
			return true
		}
	}
	if strings.TrimSpace(m.compose.to.Value()) != "" ||
		strings.TrimSpace(m.compose.cc.Value()) != "" ||
		strings.TrimSpace(m.compose.bcc.Value()) != "" ||
		strings.TrimSpace(m.compose.subject.Value()) != "" {
		return true
	}
	return len(m.attachments) > 0
}

func (m *Model) beginDiscardConfirm() {
	m.pendingDiscard = true
	m.status = "Discard unsent message?  · y discard, n keep editing"
	m.isError = true
}

func (m *Model) cancelDiscardConfirm() {
	m.pendingDiscard = false
	m.reopenEditor = false
	m.reopenRaw = ""
	if strings.Contains(m.status, "Discard unsent message?") {
		m.status = ""
		m.isError = false
	}
}

// batchMoveCmd moves a slice of emails to dst, emitting batchDoneMsg.
func (m Model) batchMoveCmd(emails []imap.Email, dst string) tea.Cmd {
	type mv struct {
		folder string
		uid    uint32
	}
	moves := make([]mv, len(emails))
	for i, e := range emails {
		moves[i] = mv{e.Folder, e.UID}
	}
	bp := m.bulkProgress
	return func() tea.Msg {
		undos := make([]undoMove, 0, len(moves))
		for i, mv := range moves {
			destUID, err := m.imapCli().MoveMessage(nil, mv.folder, mv.uid, dst)
			if err != nil {
				return batchDoneMsg{err: fmt.Errorf("stopped after %d/%d: %w", i, len(moves), err), undo: undos}
			}
			undos = append(undos, undoMove{uid: destUID, fromFolder: mv.folder, toFolder: dst})
			if bp != nil {
				bp.moved.Add(1)
			}
		}
		return batchDoneMsg{undo: undos}
	}
}

// reselectEmail moves the list cursor back onto prev (matched by folder+UID)
// after the items were rebuilt. Rows shift whenever mail arrives or leaves, and
// keeping the bare index would silently put the cursor on a different email —
// the next x/A/M would then act on mail the user never chose. When prev is
// gone (it was just deleted/moved) the index is left where it is, so the
// cursor lands on the next row as before.
func (m *Model) reselectEmail(prev *imap.Email) {
	if prev == nil {
		return
	}
	for i, it := range m.inbox.Items() {
		if e, ok := it.(emailItem); ok && e.email.UID == prev.UID && e.email.Folder == prev.Folder {
			m.inbox.Select(i)
			return
		}
	}
}

// removeFromList drops targets (matched by folder+UID) from the visible list
// and rebuilds it. If the cursor email survives, the cursor stays on it
// (as reselectEmail does after a reload); if it was removed, the cursor
// lands on the row that followed it, exactly as after today's post-move
// reload. Marks are cleared as a reload would. It never touches the server:
// the caller fires the same MOVE command as before, and any error there
// ends in a full reload.
func (m *Model) removeFromList(targets []imap.Email) tea.Cmd {
	key := func(e imap.Email) string { return e.Folder + "\x00" + strconv.FormatUint(uint64(e.UID), 10) }
	gone := make(map[string]bool, len(targets))
	for _, e := range targets {
		gone[key(e)] = true
	}
	if m.pendingRemoval == nil {
		m.pendingRemoval = make(map[removalKey]bool)
	}
	for _, k := range m.removalKeys(targets) {
		m.pendingRemoval[k] = true
	}
	prev := selectedEmail(m.inbox)
	idx := m.inbox.Index()
	// Grouped ToScreen: headers vanish with their groups, so index arithmetic
	// drifts. Remember the email that should take the cursor instead.
	var successor *imap.Email
	if m.groupedView() {
		successor = survivingEmailNear(m.inbox.Items(), idx, func(e imap.Email) bool { return gone[key(e)] })
	}
	above := 0 // removed rows above the cursor shift the next row up
	for i, it := range m.inbox.Items() {
		if i >= idx {
			break
		}
		if e, ok := it.(emailItem); ok && gone[key(e.email)] {
			above++
		}
	}
	kept := m.emails[:0:0]
	for _, e := range m.emails {
		if !gone[key(e)] {
			kept = append(kept, e)
		}
	}
	m.emails = kept
	if snap, ok := m.folderCache[cacheKey(m.activeAccountName(), m.activeFolder())]; ok {
		keptSnap := snap.emails[:0:0]
		for _, e := range snap.emails {
			if !gone[e.Folder+"\x00"+strconv.FormatUint(uint64(e.UID), 10)] {
				keptSnap = append(keptSnap, e)
			}
		}
		snap.emails = keptSnap
		m.folderCache[cacheKey(m.activeAccountName(), m.activeFolder())] = snap
	}
	m.markedUIDs = make(map[uint32]bool)
	cmd := m.sortEmails()
	if prev != nil && !gone[key(*prev)] {
		m.reselectEmail(prev)
		return cmd
	}
	if successor != nil {
		m.reselectEmail(successor)
		return cmd
	}
	idx -= above
	n := len(m.inbox.Items())
	if idx >= n {
		idx = n - 1
	}
	if idx < 0 {
		idx = 0
	}
	if n > 0 {
		m.inbox.Select(nearestEmailRow(m.inbox.Items(), idx))
	}
	return cmd
}

// survivingEmailNear returns the first email row after idx that is not
// removed, else the last one before it, else nil.
func survivingEmailNear(items []list.Item, idx int, removed func(imap.Email) bool) *imap.Email {
	for i := idx + 1; i < len(items); i++ {
		if e, ok := items[i].(emailItem); ok && !removed(e.email) {
			return &e.email
		}
	}
	for i := idx - 1; i >= 0; i-- {
		if e, ok := items[i].(emailItem); ok && !removed(e.email) {
			return &e.email
		}
	}
	return nil
}

// nearestEmailRow returns idx, or — when idx is a ToScreen group header —
// the first email row after it, else the last one before it. Screening the
// last mail of a group must not park the cursor on the next header, where
// I/O/F/P would act on nothing.
func nearestEmailRow(items []list.Item, idx int) int {
	if idx < 0 || idx >= len(items) {
		return idx
	}
	if _, ok := items[idx].(groupHeaderItem); !ok {
		return idx
	}
	for i := idx + 1; i < len(items); i++ {
		if _, ok := items[i].(emailItem); ok {
			return i
		}
	}
	for i := idx - 1; i >= 0; i-- {
		if _, ok := items[i].(emailItem); ok {
			return i
		}
	}
	return idx
}

// removalKeys names targets for pendingRemoval under the active account.
func (m Model) removalKeys(targets []imap.Email) []removalKey {
	acct := m.activeAccountName()
	keys := make([]removalKey, len(targets))
	for i, e := range targets {
		keys[i] = removalKey{account: acct, folder: e.Folder, uid: e.UID}
	}
	return keys
}

// optimisticRemove drops targets from the list (removeFromList) and returns
// the list command batched with move, whose done message is tagged with the
// removed keys so its handler releases exactly those. move must end in
// batchDoneMsg or autoScreenDoneMsg; build it before calling (it may read
// the rows about to be removed).
func (m *Model) optimisticRemove(targets []imap.Email, move tea.Cmd) tea.Cmd {
	keys := m.removalKeys(targets)
	if len(keys) > 0 {
		m.pendingBatches++ // released by the tagged done message
	}
	listCmd := m.removeFromList(targets)
	return tea.Batch(listCmd, releaseOnDone(keys, move))
}

// releaseOnDone tags the done message of an optimistic MOVE command with
// the pendingRemoval keys it covers.
func releaseOnDone(keys []removalKey, cmd tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		switch msg := cmd().(type) {
		case batchDoneMsg:
			msg.removed = keys
			return msg
		case autoScreenDoneMsg:
			msg.removed = keys
			return msg
		default:
			return msg
		}
	}
}

// releasePending ends the optimistic window for keys. On error it also
// drops the source folders' snapshots: they were trimmed optimistically and
// the server is the truth now, so the next switch must not serve them.
func (m *Model) releasePending(keys []removalKey, failed bool) {
	if len(keys) > 0 && m.pendingBatches > 0 {
		m.pendingBatches--
	}
	for _, k := range keys {
		delete(m.pendingRemoval, k)
		if failed {
			delete(m.folderCache, cacheKey(k.account, k.folder))
		}
	}
}

// withoutPending filters rows whose optimistic MOVE is still in flight out of
// a fetch result for account ("" = active). A fetch that started before the
// MOVE still lists them; showing them would resurface a just-deleted row.
func (m Model) withoutPending(account string, emails []imap.Email) []imap.Email {
	if len(m.pendingRemoval) == 0 {
		return emails
	}
	if account == "" {
		account = m.activeAccountName()
	}
	out := make([]imap.Email, 0, len(emails))
	for _, e := range emails {
		if !m.pendingRemoval[removalKey{account: account, folder: e.Folder, uid: e.UID}] {
			out = append(out, e)
		}
	}
	return out
}

// withPendingSeen overlays the wanted \Seen state of in-flight n toggles on
// a fetch result for account ("" = active), in place. A fetch that started
// before the STORE still carries the old flag; applying it would make the
// row snap back until the STORE's reply arrives.
func (m Model) withPendingSeen(account string, emails []imap.Email) []imap.Email {
	if len(m.pendingSeen) == 0 {
		return emails
	}
	if account == "" {
		account = m.activeAccountName()
	}
	for i := range emails {
		if seen, ok := m.pendingSeen[removalKey{account: account, folder: emails[i].Folder, uid: emails[i].UID}]; ok {
			emails[i].Seen = seen
		}
	}
	return emails
}

// inSyntheticView reports an off-tab view whose rows are not one folder
// (Search, Everything, Thread, Sender, Merged: …); activeFolder() maps it to
// the tab underneath.
func (m Model) inSyntheticView() bool {
	return m.offTabFolder != "" && m.offTabFolder != "Spam" && m.offTabFolder != "Drafts"
}

// openVirtualFolder opens Drafts or Spam (gd / gS / :go-spam): switches to its
// tab when tab_order lists it, otherwise shows it off-tab.
func (m *Model) openVirtualFolder(label string) (tea.Model, tea.Cmd) {
	for i, f := range m.folders {
		if f != label {
			continue
		}
		if i == m.activeFolderI && m.offTabFolder == "" {
			return *m, nil
		}
		m.activeFolderI = i
		m.leaveSyntheticView()
		return *m, m.loadActiveFolder()
	}
	m.loading = true
	m.offTabFolder = label
	m.imapSearchText = ""
	m.status = label + " folder — press R to reload, tab to leave"
	m.refreshing = false
	return *m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(folderLabelToIMAP(label, m.cfg.Folders)))
}

// leaveSyntheticView drops the off-tab/search state, as esc does, so the
// next load of the tab folder is applied to the visible list.
func (m *Model) leaveSyntheticView() {
	m.offTabFolder = ""
	m.imapSearchResults = false
	m.imapSearchText = ""
}

// sameSenderIn returns every loaded email from the same normalized sender
// as e in folder — mirrors the ToScreen sender expansion batchScreenerCmd
// performs on the server, so the list matches what the server will do.
func (m Model) sameSenderIn(e imap.Email, folder string) []imap.Email {
	s := normalizedSender(e.From)
	var out []imap.Email
	for _, x := range m.emails {
		if x.Folder == folder && normalizedSender(x.From) == s {
			out = append(out, x)
		}
	}
	return out
}

// refreshActiveFolderCmd re-fetches the visible folder without hiding the
// list: the cached rows stay, the header shows ↻ until emailsLoadedMsg.
func (m *Model) refreshActiveFolderCmd() tea.Cmd {
	m.refreshing = true
	return m.fetchFolderCmd(m.activeFolder())
}

// loadActiveFolder is what every tab switch calls. With a cached snapshot
// (and instant_folder_switch on) the list appears at once and the header
// shows ↻ until the fresh fetch lands; otherwise the spinner path as before.
func (m *Model) loadActiveFolder() tea.Cmd {
	folder := m.activeFolder()
	if m.cfg.UI.InstantSwitch() {
		if snap, ok := m.folderCache[cacheKey(m.activeAccountName(), folder)]; ok {
			m.emails = snap.emails
			m.markedUIDs = make(map[uint32]bool)
			m.filterActive, m.filterText = false, ""
			m.loading = false
			listCmd := m.sortEmails()
			return tea.Batch(listCmd, m.refreshActiveFolderCmd())
		}
	}
	m.loading = true
	m.refreshing = false
	return tea.Batch(m.spinner.Tick, m.fetchFolderCmd(folder))
}

// undoableMoves drops moves whose destination UID is unknown (the server sent
// no UIDPLUS COPYUID). Undoing those would mean guessing a UID in the
// destination folder and possibly moving an unrelated message.
func undoableMoves(moves []undoMove) (keep []undoMove, skipped int) {
	for _, u := range moves {
		if u.uid == 0 {
			skipped++
			continue
		}
		keep = append(keep, u)
	}
	return keep, skipped
}

// undoMovesCmd reverses a batch of moves by moving each email back to its
// original folder. Non-fatal per-email errors are reported as a batchDoneMsg.
func (m Model) undoMovesCmd(moves []undoMove) tea.Cmd {
	cli := m.imapCli()
	return func() tea.Msg {
		for i, u := range moves {
			if _, err := cli.MoveMessage(nil, u.toFolder, u.uid, u.fromFolder); err != nil {
				return batchDoneMsg{err: fmt.Errorf("undo stopped after %d/%d: %w", i, len(moves), err)}
			}
		}
		return undoDoneMsg{}
	}
}

// batchScreenerCmd runs a screener action (I/O/F/P) on multiple emails.
// screenerDst is the folder a screener key (I/O/F/P/$) moves mail to.
func screenerDst(f config.FoldersConfig, action string) string {
	switch action {
	case "I":
		return f.Inbox
	case "O":
		return f.ScreenedOut
	case "F":
		return f.Feed
	case "P":
		return f.PaperTrail
	case "$":
		return f.Spam
	}
	return ""
}

func (m Model) batchScreenerCmd(emails []imap.Email, action string) tea.Cmd {
	sc := m.screener
	cfg := m.cfg
	type op struct {
		from, srcFolder string
		uid             uint32
		dst             string
	}
	ops := make([]op, 0, len(emails))
	for _, e := range emails {
		ops = append(ops, op{e.From, e.Folder, e.UID, screenerDst(cfg.Folders, action)})
	}
	bp := m.bulkProgress
	return func() tea.Msg {
		if err := m.validateScreenerSafety(); err != nil {
			return batchDoneMsg{err: err}
		}
		expandedOps := ops
		if len(emails) == 1 && len(m.markedUIDs) == 0 && emails[0].Folder == cfg.Folders.ToScreen {
			sender := normalizedSender(emails[0].From)
			uids, err := m.imapCli().SearchUIDs(nil, cfg.Folders.ToScreen)
			if err != nil {
				return batchDoneMsg{err: err}
			}
			expandedOps = nil
			for start := 0; start < len(uids); start += 200 {
				end := start + 200
				if end > len(uids) {
					end = len(uids)
				}
				batch, err := m.imapCli().FetchHeadersByUID(nil, cfg.Folders.ToScreen, uids[start:end])
				if err != nil {
					return batchDoneMsg{err: err}
				}
				for _, e := range batch {
					if normalizedSender(e.From) == sender {
						var dst string
						switch action {
						case "I":
							dst = cfg.Folders.Inbox
						case "O":
							dst = cfg.Folders.ScreenedOut
						case "F":
							dst = cfg.Folders.Feed
						case "P":
							dst = cfg.Folders.PaperTrail
						case "$":
							dst = cfg.Folders.Spam
						}
						expandedOps = append(expandedOps, op{e.From, e.Folder, e.UID, dst})
					}
				}
			}
		}
		snapshot := sc.Snapshot()
		seenSenders := make(map[string]bool)
		// touched lists the senders whose list entries this batch changes, so
		// a rollback reverts only those and leaves entries other instances
		// wrote meanwhile alone.
		var touched []string
		for _, o := range expandedOps {
			sender := normalizedSender(o.from)
			if seenSenders[sender] {
				continue
			}
			seenSenders[sender] = true
			touched = append(touched, o.from)
			var err error
			switch action {
			case "I":
				err = sc.Approve(o.from)
			case "O":
				err = sc.Block(o.from)
			case "F":
				err = sc.MarkFeed(o.from)
			case "P":
				err = sc.MarkPaperTrail(o.from)
			case "$":
				err = sc.MarkSpam(o.from)
			}
			if err != nil {
				_ = sc.Restore(snapshot, touched...)
				return batchDoneMsg{err: err}
			}
		}
		var undos []undoMove
		for i, o := range expandedOps {
			if o.dst != "" && o.dst != o.srcFolder {
				destUID, err := m.imapCli().MoveMessage(nil, o.srcFolder, o.uid, o.dst)
				if err != nil {
					var rollbackErrs []string
					for j := len(undos) - 1; j >= 0; j-- {
						u := undos[j]
						if _, undoErr := m.imapCli().MoveMessage(nil, u.toFolder, u.uid, u.fromFolder); undoErr != nil {
							rollbackErrs = append(rollbackErrs, fmt.Sprintf("%s:%d→%s (%v)", u.toFolder, u.uid, u.fromFolder, undoErr))
						}
					}
					if restoreErr := sc.Restore(snapshot, touched...); restoreErr != nil {
						rollbackErrs = append(rollbackErrs, "screener restore: "+restoreErr.Error())
					}
					if len(rollbackErrs) > 0 {
						return batchDoneMsg{err: fmt.Errorf("stopped after %d/%d: %w (rollback failed: %s)", i, len(expandedOps), err, strings.Join(rollbackErrs, "; "))}
					}
					return batchDoneMsg{err: fmt.Errorf("stopped after %d/%d: %w", i, len(expandedOps), err)}
				}
				undos = append(undos, undoMove{uid: destUID, fromFolder: o.srcFolder, toFolder: o.dst})
			}
			if bp != nil {
				bp.moved.Add(1)
			}
		}
		return batchDoneMsg{}
	}
}

// markAllSeenCmd marks every currently loaded email in the folder as \Seen.
func (m Model) markAllSeenCmd() tea.Cmd {
	type op struct {
		folder string
		uid    uint32
	}
	var ops []op
	for _, e := range m.emails {
		if !e.Seen {
			ops = append(ops, op{e.Folder, e.UID})
		}
	}
	if len(ops) == 0 {
		return nil
	}
	return func() tea.Msg {
		for _, o := range ops {
			if err := m.imapCli().MarkSeen(nil, o.folder, o.uid); err != nil {
				return batchDoneMsg{err: err}
			}
		}
		return batchDoneMsg{}
	}
}

// classifyForScreen classifies a slice of inbox emails in-memory (O(1) map
// lookups) and returns planned moves. emails must live at least as long as the
// returned moves (pointers into the slice are stored).
func (m Model) classifyForScreen(emails []imap.Email) []autoScreenMove {
	screenMoves, err := screener.ClassifyForScreen(m.screener, emails, m.cfg.Folders)
	if err != nil {
		return nil
	}
	// Convert screener.ScreenMove to UI autoScreenMove
	moves := make([]autoScreenMove, len(screenMoves))
	for i, sm := range screenMoves {
		moves[i] = autoScreenMove{email: sm.Email, dst: sm.Dst}
	}
	return moves
}

// execDomainScreen applies a confirmed domain-level screener mutation
// (Approve or Block on a "@domain" entry). Reloads the active folder so the
// view reflects any senders that have just been reclassified.
func (m Model) execDomainScreen(op *pendingDomainAction) (tea.Model, tea.Cmd) {
	var err error
	switch op.action {
	case "I":
		err = m.screener.Approve(op.entry)
	case "O":
		err = m.screener.Block(op.entry)
	default:
		m.status = "internal error: unknown domain action"
		m.isError = true
		return m, nil
	}
	if err != nil {
		m.status = fmt.Sprintf("Domain screen failed: %v", err)
		m.isError = true
		return m, nil
	}
	verb := "approved"
	if op.action == "O" {
		verb = "blocked"
	}
	m.status = fmt.Sprintf("Domain %s %s.", op.entry, verb)
	m.loading = true
	m.refreshing = false
	return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
}

// maybeNotifyInbox dispatches desktop notifications for the freshly fetched
// emails. moves describes where each email is heading after auto-screening
// (pass nil if no auto-screen pass ran). folder is the IMAP source-folder
// name the fetch came from. No-op when the notifier is disabled.
//
// All folder values are converted to UI labels ("Inbox", "PaperTrail", …)
// before the notifier sees them so [notifications].folders works regardless
// of whether the user kept default IMAP names or set custom ones (e.g.
// folders.papertrail = "HEY/Paper Trail").
//
// Reports activity on the TUI status bar so the user can confirm the pipeline
// is wired up — notifications themselves are easy to miss.
func (m *Model) maybeNotifyInbox(folder string, emails []imap.Email, moves []autoScreenMove) {
	if !m.notifier.Enabled() || len(emails) == 0 {
		return
	}
	folderLabel := m.cfg.Folders.LabelFor(folder)
	dstByUID := make(map[uint32]string, len(moves))
	for _, mv := range moves {
		if mv.email != nil {
			dstByUID[mv.email.UID] = m.cfg.Folders.LabelFor(mv.dst)
		}
	}
	// State key uses the IMAP folder name (stable across upgrades — the
	// label may change as we rename folders or add aliases). The label is
	// only used for the allowlist comparison.
	res := m.notifier.MaybeNotify(m.activeAccount().Name, folder, folderLabel, emails, dstByUID, m.screener, m.notifyState)
	switch {
	case res.Failed > 0:
		m.status = fmt.Sprintf("Notification command failed (%d): %s", res.Failed, res.Err)
		m.isError = true
	case res.Sent > 0:
		m.status = fmt.Sprintf("Notified %d VIP sender(s) in %s.", res.Sent, folderLabel)
	case !res.HadBaseline:
		m.status = fmt.Sprintf("Notify baseline set for %s (UID %d). New mail from now on will notify.", folderLabel, res.MaxUIDObserved)
	case res.NewSinceBase == 0:
		// No new emails — silent (avoid noisy status on every refresh).
	case res.MatchedNotify == 0:
		m.status = fmt.Sprintf("Notify check %s: %d new email(s), 0 from VIPs (baseline UID %d → %d).",
			folderLabel, res.NewSinceBase, res.Baseline, res.MaxUIDObserved)
	case res.FolderAllowed == 0:
		m.status = fmt.Sprintf("Notify check %s: %d VIP email(s), but destination not in allowlist (folders=%v).",
			folderLabel, res.MatchedNotify, m.cfg.Notifications.Resolved().Folders)
	}
}

// previewAutoScreen classifies the currently loaded inbox emails (no IMAP).
func (m Model) previewAutoScreen() []autoScreenMove {
	return m.classifyForScreen(m.emails)
}

// deepScreenCmd is phase 1: just UID SEARCH — fast regardless of mailbox size.
// Returns deepScreenCountMsg so the UI can show the total before phase 2 starts.
func (m Model) deepScreenCmd() tea.Cmd {
	inboxFolder := m.cfg.Folders.Inbox
	return func() tea.Msg {
		uids, err := m.imapCli().SearchUIDs(nil, inboxFolder)
		if err != nil {
			return errMsg{err}
		}
		return deepScreenCountMsg{uids: uids, total: len(uids)}
	}
}

// deepScreenClassifyCmd is phase 2: fetch ONE batch of UIDs (1000 at a time)
// and return deepScreenBatchMsg so the UI can show per-batch progress.
// accumulated holds headers already fetched in prior batches.
func (m Model) deepScreenClassifyCmd(accumulated []imap.Email, remaining []uint32, total int) tea.Cmd {
	inboxFolder := m.cfg.Folders.Inbox
	const batchSize = 1000
	return func() tea.Msg {
		end := batchSize
		if end > len(remaining) {
			end = len(remaining)
		}
		batch, err := m.imapCli().FetchHeadersByUID(nil, inboxFolder, remaining[:end])
		if err != nil {
			return errMsg{err}
		}
		return deepScreenBatchMsg{
			emails:    append(accumulated, batch...),
			remaining: remaining[end:],
			total:     total,
		}
	}
}

// spyScanCmd scans all emails in the current folder for spy pixels.
// Fetches the full UID list from the server, skips already-scanned UIDs,
// and returns results via message for the Update loop to merge.
func (m Model) spyScanCmd() tea.Cmd {
	folder := m.activeFolder()
	cli := m.bgImapCli()
	// Copy scanned set to avoid concurrent read.
	alreadyScanned := make(map[string]bool, len(m.spyScannedKeys))
	for k, v := range m.spyScannedKeys {
		alreadyScanned[k] = v
	}

	return func() tea.Msg {
		// Fetch all UIDs in the folder from the server.
		allUIDs, err := cli.SearchUIDs(nil, folder)
		if err != nil {
			return spyScanProgressMsg{err: err}
		}
		// Filter to only unscanned UIDs.
		var uids []uint32
		for _, uid := range allUIDs {
			if !alreadyScanned[spyPixelKey(folder, uid)] {
				uids = append(uids, uid)
			}
		}
		if len(uids) == 0 {
			return spyScanProgressMsg{done: true}
		}

		total := len(uids)
		var spyFound []string
		var allScanned []string
		found := 0
		for i, uid := range uids {
			spy, err := cli.ScanSpyPixels(nil, folder, uid)
			if err != nil {
				return spyScanProgressMsg{
					err: err, scanned: i, total: total, found: found,
					spyKeys: spyFound, scannedKeys: allScanned,
				}
			}
			key := spyPixelKey(folder, uid)
			allScanned = append(allScanned, key)
			if spy.Count > 0 {
				found++
				spyFound = append(spyFound, key)
			}
		}
		return spyScanProgressMsg{
			scanned: total, total: total, found: found, done: true,
			spyKeys: spyFound, scannedKeys: allScanned,
		}
	}
}

// resetToScreenSearchCmd is phase 1: just count UIDs in ToScreen so we can
// show the user a confirmation before moving anything.
func (m Model) resetToScreenSearchCmd() tea.Cmd {
	folder := m.cfg.Folders.ToScreen
	return func() tea.Msg {
		uids, err := m.imapCli().SearchUIDs(nil, folder)
		if err != nil {
			return errMsg{err}
		}
		return resetToScreenReadyMsg{uids: uids}
	}
}

// resetToScreenMoveCmd bulk-moves all given UIDs from ToScreen back to Inbox.
func (m Model) resetToScreenMoveCmd(uids []uint32) tea.Cmd {
	src := m.cfg.Folders.ToScreen
	dst := m.cfg.Folders.Inbox
	return func() tea.Msg {
		for i, uid := range uids {
			if _, err := m.imapCli().MoveMessage(nil, src, uid, dst); err != nil {
				return batchDoneMsg{err: fmt.Errorf("stopped after %d/%d: %w", i, len(uids), err)}
			}
		}
		return batchDoneMsg{}
	}
}

// ensureFoldersCmd creates any configured folders that don't exist yet.
func (m Model) ensureFoldersCmd() tea.Cmd {
	f := m.cfg.Folders
	folders := []string{
		f.Inbox, f.Sent, f.Trash, f.Drafts,
		f.ToScreen, f.Feed, f.PaperTrail, f.ScreenedOut,
		f.Archive, f.Waiting, f.Scheduled, f.Someday, f.Spam,
	}
	if f.Work != "" {
		folders = append(folders, f.Work)
	}
	return func() tea.Msg {
		created, err := m.imapCli().EnsureFolders(nil, folders)
		return ensureFoldersDoneMsg{created: created, err: err}
	}
}

// deleteAllSearchCmd is phase 1: count UIDs in the current folder before
// asking for confirmation.
func (m Model) deleteAllSearchCmd() tea.Cmd {
	folder := m.activeFolder()
	return func() tea.Msg {
		uids, err := m.imapCli().SearchUIDs(nil, folder)
		if err != nil {
			return errMsg{err}
		}
		return deleteAllReadyMsg{uids: uids, folder: folder}
	}
}

// emptyTrashSearchCmd is like deleteAllSearchCmd but always targets Trash.
func (m Model) emptyTrashSearchCmd() tea.Cmd {
	folder := m.cfg.Folders.Trash
	return func() tea.Msg {
		uids, err := m.imapCli().SearchUIDs(nil, folder)
		if err != nil {
			return errMsg{err}
		}
		return deleteAllReadyMsg{uids: uids, folder: folder}
	}
}

// deleteAllExecCmd permanently deletes all given UIDs from folder.
func (m Model) deleteAllExecCmd(folder string, uids []uint32) tea.Cmd {
	return func() tea.Msg {
		return batchDoneMsg{err: m.imapCli().ExpungeAll(nil, folder, uids)}
	}
}

// fetchFolderCountsCmd fetches unseen counts for the four watched tabs in the
// background using IMAP STATUS (no SELECT, very fast).
func (m Model) fetchFolderCountsCmd() tea.Cmd {
	folders := map[string]string{
		"Inbox":      m.cfg.Folders.Inbox,
		"PaperTrail": m.cfg.Folders.PaperTrail,
		"Waiting":    m.cfg.Folders.Waiting,
		"Scheduled":  m.cfg.Folders.Scheduled,
	}
	return func() tea.Msg {
		counts, _ := m.bgImapCli().FetchUnseenCounts(nil, folders)
		return folderCountsMsg{counts: counts}
	}
}

// scheduleBgSync returns a Cmd that fires bgSyncTickMsg after the configured
// interval. Returns nil (no-op) when bg_sync_interval = 0 (disabled).
func (m Model) scheduleBgSync() tea.Cmd {
	mins := m.cfg.UI.BgSyncInterval
	if mins <= 0 {
		return nil
	}
	return tea.Tick(time.Duration(mins)*time.Minute, func(time.Time) tea.Msg { return bgSyncTickMsg{} })
}

// scheduleMarkAsReadTimer returns a Cmd that fires markAsReadTimerMsg after the configured
// delay. Returns nil (no-op) when mark_as_read_after_secs = 0 (immediate marking).
func (m Model) scheduleMarkAsReadTimer(uid uint32, folder string) tea.Cmd {
	secs := m.cfg.UI.MarkAsReadAfterSecs
	if secs <= 0 {
		return nil // immediate marking handled elsewhere
	}
	return tea.Tick(time.Duration(secs)*time.Second, func(time.Time) tea.Msg {
		return markAsReadTimerMsg{uid: uid, folder: folder}
	})
}

// bgFetchInboxCmd silently fetches inbox headers for background screening.
// Errors are swallowed — a transient network hiccup shouldn't disrupt the UI.
func (m Model) bgFetchInboxCmd() tea.Cmd {
	account := m.activeAccountName()
	n := m.windowFor(m.cfg.Folders.Inbox)
	return func() tea.Msg {
		m.bgImapCli().ResetMailboxSelection() // force fresh SELECT to see new messages
		emails, err := m.bgImapCli().FetchHeaders(nil, m.cfg.Folders.Inbox, n)
		if err != nil {
			// Return nil to let the next scheduled tick retry naturally.
			// Returning bgSyncTickMsg{} here creates an infinite loop on persistent errors!
			return bgInboxFetchedMsg{emails: nil, account: account} // signal completion even on error
		}
		return bgInboxFetchedMsg{emails: emails, account: account}
	}
}

// prefetchList returns the IMAP names of every tab folder that is neither
// exclude nor already cached, ToScreen first (the most common first switch).
func (m Model) prefetchList(exclude string) []string {
	account := m.activeAccountName()
	var out []string
	add := func(f string) {
		if f == "" || f == exclude {
			return
		}
		if _, ok := m.folderCache[cacheKey(account, f)]; ok {
			return
		}
		for _, x := range out {
			if x == f {
				return
			}
		}
		out = append(out, f)
	}
	add(m.cfg.Folders.ToScreen)
	for _, label := range m.folders {
		add(folderLabelToIMAP(label, m.cfg.Folders))
	}
	return out
}

// prefetchFoldersCmd fetches remaining[0] on bgImapCli() and hands the rest
// back through folderPrefetchedMsg so folders load one after another.
// bgImapCli() falls back to the primary connection when the account has no
// background client; then the prefetch shares it with user actions.
func (m Model) prefetchFoldersCmd(remaining []string) tea.Cmd {
	if len(remaining) == 0 {
		return nil
	}
	cli := m.bgImapCli()
	account := m.activeAccountName()
	folder, rest := remaining[0], remaining[1:]
	n := m.cfg.UI.InboxCount
	return func() tea.Msg {
		if cli == nil {
			return folderPrefetchedMsg{account: account, folder: folder, remaining: rest}
		}
		emails, err := cli.FetchHeaders(nil, folder, n)
		if err != nil {
			return folderPrefetchedMsg{account: account, folder: folder, remaining: rest}
		}
		return folderPrefetchedMsg{account: account, folder: folder, emails: emails, remaining: rest}
	}
}

// bgFetchVipFolderCmd silently fetches headers from one configured
// notification folder (other than Inbox, which is handled by the regular bg
// sync). The result feeds straight into the notifier — no auto-screening,
// no UI mutation beyond a brief status update.
func (m Model) bgFetchVipFolderCmd(folder string) tea.Cmd {
	return func() tea.Msg {
		cli := m.bgImapCli()
		if cli == nil {
			return bgVipFolderFetchedMsg{folder: folder, emails: nil}
		}
		cli.ResetMailboxSelection()
		emails, err := cli.FetchHeaders(nil, folder, m.cfg.UI.InboxCount)
		if err != nil {
			return bgVipFolderFetchedMsg{folder: folder, emails: nil}
		}
		return bgVipFolderFetchedMsg{folder: folder, emails: emails}
	}
}

// vipNotifyFolders returns the configured non-Inbox folder labels (mapped to
// IMAP folder names) that should be polled for VIP notifications by the
// background sync. Empty when the notifier is disabled or only "Inbox" is set.
func (m Model) vipNotifyFolders() []string {
	if !m.notifier.Enabled() {
		return nil
	}
	cfg := m.cfg.Notifications.Resolved()
	var out []string
	for _, label := range cfg.Folders {
		if strings.EqualFold(label, "Inbox") {
			continue // Inbox is already covered by bgFetchInboxCmd
		}
		if dst := folderLabelToIMAP(label, m.cfg.Folders); dst != "" {
			out = append(out, dst)
		}
	}
	return out
}

// folderLabelToIMAP maps a UI folder label (e.g. "PaperTrail") to its
// configured IMAP folder name. Returns "" for unknown labels.
func folderLabelToIMAP(label string, fc config.FoldersConfig) string {
	switch strings.ToLower(label) {
	case "inbox":
		return fc.Inbox
	case "sent":
		return fc.Sent
	case "trash":
		return fc.Trash
	case "drafts":
		return fc.Drafts
	case "toscreen":
		return fc.ToScreen
	case "feed":
		return fc.Feed
	case "papertrail":
		return fc.PaperTrail
	case "screenedout":
		return fc.ScreenedOut
	case "archive":
		return fc.Archive
	case "waiting":
		return fc.Waiting
	case "scheduled":
		return fc.Scheduled
	case "someday":
		return fc.Someday
	case "spam":
		return fc.Spam
	case "work":
		return fc.Work
	}
	return ""
}

// bgExecAutoScreenCmd silently moves emails and returns bgScreenDoneMsg.
func (m Model) bgExecAutoScreenCmd(moves []autoScreenMove) tea.Cmd {
	plan := autoScreenPlan(moves) // by value: never read mv.email in the goroutine
	total := len(plan)
	return func() tea.Msg {
		moved := 0
		for _, mv := range plan {
			if _, err := m.bgImapCli().MoveMessage(nil, mv.src, mv.uid, mv.dst); err != nil {
				break
			}
			moved++
		}
		return bgScreenDoneMsg{moved: moved, total: total}
	}
}

// execAutoScreenCmd performs the IMAP moves for a pre-approved list of moves.
func (m Model) execAutoScreenCmd(moves []autoScreenMove) tea.Cmd {
	bp := m.bulkProgress
	plan := autoScreenPlan(moves) // by value: never read mv.email in the goroutine
	return func() tea.Msg {
		for i, mv := range plan {
			if _, err := m.imapCli().MoveMessage(nil, mv.src, mv.uid, mv.dst); err != nil {
				return autoScreenDoneMsg{moved: i, err: err}
			}
			if bp != nil {
				bp.moved.Add(1)
			}
		}
		return autoScreenDoneMsg{moved: len(plan)}
	}
}

func (m Model) screenerCmd(e *imap.Email, action string) tea.Cmd {
	folder := m.activeFolder()
	return func() tea.Msg {
		var dst string
		var addErr error
		switch action {
		case "I":
			addErr = m.screener.Approve(e.From)
			dst = m.cfg.Folders.Inbox
		case "O":
			addErr = m.screener.Block(e.From)
			dst = m.cfg.Folders.ScreenedOut
		case "F":
			addErr = m.screener.MarkFeed(e.From)
			dst = m.cfg.Folders.Feed
		case "P":
			addErr = m.screener.MarkPaperTrail(e.From)
			dst = m.cfg.Folders.PaperTrail
		case "$":
			addErr = m.screener.MarkSpam(e.From)
			dst = m.cfg.Folders.Spam
		}
		if addErr != nil {
			return errMsg{addErr}
		}
		if dst != "" && dst != folder {
			if _, err := m.imapCli().MoveMessage(nil, folder, e.UID, dst); err != nil {
				return errMsg{err}
			}
		}
		return screenDoneMsg{}
	}
}

// ── Update ────────────────────────────────────────────────────────────────

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.MouseMsg:
		if m.state == stateInbox && msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft && msg.Y == 0 {
			// Click on tab bar — compute zones and match.
			_, zones := folderTabs(m.folders, "", m.folderCounts)
			offX := 0
			if len(m.accounts) > 1 {
				offX = len("  "+m.activeAccount().Name+" ·") + 2
			}
			clickX := msg.X - offX
			for _, z := range zones {
				if clickX >= z.xStart && clickX < z.xEnd {
					if z.folderIndex == m.activeFolderI && m.offTabFolder == "" {
						return m, nil // already on this tab
					}
					m.activeFolderI = z.folderIndex
					m.leaveSyntheticView()
					return m, m.loadActiveFolder()
				}
			}
		}
		// Fall through — let other components handle mouse events (scroll, etc.)

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		listH := msg.Height - 4
		if listH < 5 {
			listH = 5
		}
		if m.inbox.Width() == 0 {
			m.inbox = newInboxList(msg.Width, listH, m.cfg.Folders.Sent, m.cfg.Folders.Drafts)
			applyListKeymap(&m.inbox, m.keys)
		} else {
			m.inbox.SetSize(msg.Width, listH)
		}
		m.reader = newReader(msg.Width, msg.Height-3)
		applyViewportKeymap(&m.reader, m.keys)
		m.compose.setWidth(msg.Width)
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case emailsLoadedMsg:
		// Fewer rows than requested: the server has nothing beyond this list,
		// so j/d at the bottom never fires a load-more fetch for it.
		if w := m.windowFor(msg.folder); w > 0 {
			if m.folderComplete == nil {
				m.folderComplete = make(map[string]bool)
			}
			m.folderComplete[cacheKey(msg.account, msg.folder)] = len(msg.emails) < w
		}
		// Consumed only by an applied Inbox load (set by the error reload
		// after a failed auto-screen MOVE); a stray result for another folder
		// or a cached-only result must not use it up.
		skipAutoScreen := m.skipAutoScreenOnce
		if msg.folder == m.cfg.Folders.Inbox && msg.folder == m.activeFolder() {
			m.skipAutoScreenOnce = false
		}
		msg.emails = m.withPendingTags(msg.account, m.withPendingSeen(msg.account, m.withoutPending(msg.account, msg.emails)))
		if m.folderCache == nil {
			m.folderCache = make(map[string]folderSnapshot)
		}
		m.folderCache[cacheKey(msg.account, msg.folder)] = folderSnapshot{emails: msg.emails, fetchedAt: time.Now()}
		// Apply to the visible list only if the user is still on this folder
		// of this account; a late result for another folder is cached only.
		if msg.folder != m.activeFolder() || (msg.account != "" && msg.account != m.activeAccountName()) {
			return m, nil
		}
		// Synthetic off-tab views (Search, Everything, Thread, Sender, Merged: …)
		// map activeFolder() to the tab underneath; never overwrite their rows.
		// End spinner/↻ though: R, undo and error reloads there wait on this.
		if m.inSyntheticView() {
			if m.refreshing {
				m.refreshing = false // a ↻ result; another spinner may still run
			} else {
				m.loading = false
			}
			return m, nil
		}
		// Startup prefetch: after the first folder ever applies to the visible
		// list, warm the cache for the other tab folders on the background
		// connection so later switches are instant too.
		var prefetchCmd tea.Cmd
		if !m.prefetched && m.cfg.UI.InstantSwitch() {
			m.prefetched = true
			prefetchCmd = m.prefetchFoldersCmd(m.prefetchList(msg.folder))
		}
		// A background refresh (↻, list visible) keeps marks on rows that
		// still exist and the / filter; a spinner reload starts clean.
		// Spinner loads set refreshing = false, so refreshing alone tells them
		// apart; a ↻ result never touches loading (a body fetch, T, V … may
		// own the spinner right now).
		background := m.refreshing
		if background {
			m.refreshing = false
		} else {
			m.loading = false
		}

		prevCursor := selectedEmail(m.inbox) // keep the cursor on the same email after reload
		m.emails = msg.emails
		m.harvestContacts(msg.emails)
		m.applySenderRules(msg.emails)
		if background {
			kept := make(map[uint32]bool, len(m.markedUIDs))
			for _, e := range msg.emails {
				if m.markedUIDs[e.UID] {
					kept[e.UID] = true
				}
			}
			m.markedUIDs = kept
		} else {
			m.markedUIDs = make(map[uint32]bool) // clear marks on folder reload
			m.filterActive = false
			m.filterText = ""
		}
		if m.status == "" && m.startupNotice != "" {
			m.status = m.startupNotice
			m.startupNotice = ""
		}
		sortCmd := m.sortEmails() // applies sort and sets list items
		m.reselectEmail(prevCursor)

		// mailto: open compose with pre-filled fields on first inbox load.
		if m.mailto != nil {
			mp := m.mailto
			m.mailto = nil // consume once
			m.attachments = nil
			m.compose.reset()
			m.presendFromI = 0
			if mp.To != "" {
				m.compose.to.SetValue(mp.To)
			}
			if mp.CC != "" {
				m.compose.cc.SetValue(mp.CC)
				m.compose.extraVisible = true
			}
			if mp.BCC != "" {
				m.compose.bcc.SetValue(mp.BCC)
				m.compose.extraVisible = true
			}
			if mp.Subject != "" {
				m.compose.subject.SetValue(mp.Subject)
			}
			m.compose.showStartIfLong()
			m.state = stateCompose
			m.status = ""
			m.isError = false
			m.mailtoBody = mp.Body
			return m, tea.Batch(sortCmd, m.fetchFolderCountsCmd(), prefetchCmd)
		}

		// First-run welcome: show a brief intro popup.
		if config.IsFirstRun() {
			config.MarkWelcomeShown()
			m.state = stateWelcome
			return m, tea.Batch(sortCmd, m.fetchFolderCountsCmd(), prefetchCmd)
		}

		// Auto-screen: silently apply screener moves on every inbox load.
		// In-memory classification is instant; already-screened senders won't
		// appear in inbox again so this is idempotent.
		// Controlled by ui.auto_screen_on_load (default true).
		// Skip when all screener lists are empty — otherwise every email would
		// be moved to ToScreen on first run, confusing new users.
		// Skip while the 5-minute sync is mid-cycle: its MOVEs run on the
		// background connection and end with a refresh; a second MOVE for the
		// same mail would fail with a server NO.
		// Skip once right after a failed auto-screen MOVE (its error reload).
		if msg.folder == m.cfg.Folders.Inbox && m.cfg.UI.AutoScreen() && !m.screener.IsEmpty() && !m.bgSyncInProgress && !skipAutoScreen {
			if err := m.validateScreenerSafety(); err != nil {
				m.status = err.Error()
				m.isError = true
				return m, tea.Batch(sortCmd, m.fetchFolderCountsCmd(), prefetchCmd)
			}
			if moves := m.previewAutoScreen(); len(moves) > 0 {
				m.maybeNotifyInbox(msg.folder, msg.emails, moves)
				m.bulkProgress = m.newBulkOp("Screening", len(moves))
				moving := make([]imap.Email, len(moves))
				for i, mv := range moves {
					moving[i] = *mv.email
				}
				// Hidden before the first draw; MOVEs run behind it.
				return m, tea.Batch(m.optimisticRemove(moving, m.execAutoScreenCmd(moves)), m.fetchFolderCountsCmd(), m.spinner.Tick, prefetchCmd)
			}
		}
		// Notify on any folder load that matches the user's allowlist — not
		// just Inbox. Covers the case where a headless daemon has already
		// screened a VIP email out of Inbox into PaperTrail/Feed before the
		// TUI sees it; the notification still fires when the user (or the
		// next refresh) loads that destination folder.
		//
		// Convert the IMAP folder name to its UI label first so allowlists
		// written with labels (e.g. "PaperTrail") still match when the IMAP
		// folder name is custom (e.g. "HEY/Paper Trail").
		// An Inbox load during a running bg sync skips both: the sync notifies
		// with the real destinations of the mail it is about to move.
		inboxDuringBgSync := msg.folder == m.cfg.Folders.Inbox && m.bgSyncInProgress
		if !inboxDuringBgSync && m.cfg.Notifications.FolderAllowed(m.cfg.Folders.LabelFor(msg.folder)) {
			m.maybeNotifyInbox(msg.folder, msg.emails, nil)
		}
		return m, tea.Batch(sortCmd, m.fetchFolderCountsCmd(), prefetchCmd)

	case folderCountsMsg:
		m.folderCounts = msg.counts
		return m, nil

	case ensureFoldersDoneMsg:
		m.loading = false
		if msg.err != nil {
			m.status = msg.err.Error()
			m.isError = true
			return m, nil
		}
		if len(msg.created) > 0 {
			m.status = fmt.Sprintf("Created %d folder(s): %s", len(msg.created), strings.Join(msg.created, ", "))
		}
		return m, nil

	case deleteAllReadyMsg:
		if len(msg.uids) == 0 {
			m.loading = false
			m.status = "Folder is already empty."
			return m, nil
		}
		m.loading = false
		m.pendingDeleteAll = &msg
		m.status = fmt.Sprintf("PERMANENTLY delete %d email(s) from %s?  · y to confirm, n to cancel", len(msg.uids), msg.folder)
		m.isError = true // red to make it stand out
		return m, nil

	case bodyLoadedMsg:
		m.loading = false
		m.openEmail = msg.email
		m.openBody = msg.body
		m.openHTMLBody = msg.rawHTML
		m.openWebURL = msg.webURL
		m.openAttachments = msg.attachments
		m.openSpyPixels = msg.spyPixels
		m.openRawHeaders = ""
		m.headersMode = 0
		// Track spy pixel presence for inbox indicator
		if msg.email != nil {
			key := spyPixelKey(msg.email.Folder, msg.email.UID)
			if msg.spyPixels.Count > 0 {
				m.spyPixelKeys[key] = true
			}
			if !m.spyScannedKeys[key] {
				m.spyScannedKeys[key] = true
				// Snapshot maps before launching the goroutine — copyMap must
				// run on the main goroutine so it cannot race with subsequent
				// bodyLoadedMsg / spyScanProgressMsg mutations.
				spy := copyMap(m.spyPixelKeys)
				scn := copyMap(m.spyScannedKeys)
				safeGo(func() { saveSpyPixelCache(spy, scn) })
			}
		}
		// Store References header in the email struct for threading
		if msg.email != nil {
			msg.email.References = msg.references
		}
		// Mark as seen: either immediately (if config = 0) or after timer
		uid := msg.email.UID
		folder := msg.email.Folder
		markImmediately := func() {
			safeGo(func() { _ = m.imapCli().MarkSeen(nil, folder, uid) })
			// Update local state immediately
			for i := range m.emails {
				if m.emails[i].UID == uid && m.emails[i].Folder == folder {
					m.emails[i].Seen = true
					break
				}
			}
		}
		if m.cfg.UI.MarkAsReadAfterSecs <= 0 {
			// Immediate marking (config = 0)
			markImmediately()
		} else {
			// Schedule timer-based marking (for normal reading flow only)
			m.markAsReadUID = uid
			m.markAsReadFolder = folder
		}
		// Handle pending actions - always mark immediately before launching
		if m.pendingForward || m.pendingReply || m.pendingReplyAll || m.pendingReaction {
			// Mark as read immediately when launching compose actions (preserves original behavior)
			if m.cfg.UI.MarkAsReadAfterSecs > 0 {
				markImmediately()
			}
			if m.pendingForward {
				m.pendingForward = false
				return m.launchForwardCmd()
			}
			if m.pendingReply {
				m.pendingReply = false
				return m.launchReplyCmd()
			}
			if m.pendingReplyAll {
				m.pendingReplyAll = false
				return m.launchReplyAllCmd()
			}
			if m.pendingReaction {
				m.pendingReaction = false
				return m.enterReactionMode(msg.email)
			}
		}
		m.openLinks = extractLinks(msg.body)
		_ = loadEmailIntoReader(&m.reader, msg.email, msg.body, msg.attachments, m.openSpyPixels, m.openLinks, glamourStyleFor(m.cfg.UI.Theme), m.width)
		m.state = stateReading
		// Refresh inbox list if immediate mode, or start timer
		if m.cfg.UI.MarkAsReadAfterSecs <= 0 {
			return m, m.applyFilter()
		} else {
			return m, m.scheduleMarkAsReadTimer(uid, folder)
		}

	case sendDoneMsg:
		// Emoji reactions run in the background from inbox/reader and must
		// never disturb an open compose/pre-send draft or change m.state.
		if msg.isReaction {
			m.loading = false
			if msg.err == nil && m.cfg != nil && m.cfg.Folders.Sent != "" {
				delete(m.folderCache, cacheKey(m.activeAccountName(), m.cfg.Folders.Sent))
			}
			if m.state != statePresend && m.state != stateCompose {
				if msg.err != nil {
					m.status = "Reaction failed: " + msg.err.Error()
					m.isError = true
				} else if msg.warning != "" {
					m.status = msg.warning
					m.isError = true
				} else {
					m.status = "Sent!"
					m.isError = false
				}
			}
			if msg.err == nil && msg.replyToUID > 0 {
				m.setAnsweredLocal(msg.replyToFolder, msg.replyToUID)
				return m, m.applyFilter()
			}
			return m, nil
		}

		m.sending = false
		if msg.err != nil {
			// Keep the user on pre-send with their full draft, attachments,
			// and reply tracking intact so an SMTP rejection (e.g. 550
			// unknown recipient) is impossible to miss and one `e` away from
			// fixing. Only clear requeue when no pre-send draft is held.
			if m.pendingSend != nil {
				m.state = statePresend
				m.status = "Send failed: " + msg.err.Error()
			} else {
				m.status = "Send failed: " + msg.err.Error()
				m.requeue = requeueRef{} // original queued copy stays valid
			}
			m.isError = true
			return m, nil
		}
		// SMTP succeeded — now finalize the compose session.
		if m.pendingSend != nil {
			m.harvestTypedRecipients(m.pendingSend.to, m.pendingSend.cc, m.pendingSend.bcc)
		}
		m.attachments = nil
		m.pendingSend = nil
		m.pendingIsReply = false
		if m.cfg != nil && m.cfg.Folders.Sent != "" {
			delete(m.folderCache, cacheKey(m.activeAccountName(), m.cfg.Folders.Sent))
		}
		// Sent instead of rescheduled: the queued original is superseded too.
		var requeueCleanup tea.Cmd
		if m.requeue.uid != 0 {
			r := m.requeue
			m.requeue = requeueRef{}
			requeueCleanup = m.cleanupRequeuedCmd(r)
		}
		if msg.warning != "" {
			m.status = msg.warning
			m.isError = true // show in red so user notices
			m.state = stateInbox
		} else if msg.info != "" {
			m.status = msg.info
			m.isError = false
			m.state = stateInbox
		} else {
			m.status = "Sent!"
			m.isError = false
			m.state = stateInbox
		}
		// Update local Answered flag so the reply indicator shows immediately
		// and survives local list rebuilds (cache-hit switch, optimistic
		// removal, n) until the next fetch carries the server flag.
		if msg.replyToUID > 0 {
			m.setAnsweredLocal(msg.replyToFolder, msg.replyToUID)
			return m, tea.Batch(m.applyFilter(), requeueCleanup)
		}
		return m, requeueCleanup

	case attachmentFetchedMsg:
		if m.openEmail == nil || m.openEmail.UID != msg.uid || m.openEmail.Folder != msg.folder ||
			(msg.account != "" && msg.account != m.activeAccountName()) {
			return m, nil // started on another email (or account); never apply it to this one
		}
		if msg.err != nil {
			m.status = "Attachment download: " + msg.err.Error()
			m.isError = true
			return m, nil
		}
		if msg.idx < 0 || msg.idx >= len(m.openAttachments) {
			return m, nil // the reader moved on; nothing to attach the data to
		}
		m.openAttachments[msg.idx].Data = msg.data
		m.status = ""
		switch msg.then {
		case "open":
			return m, m.downloadOpenAttachmentCmd(m.openAttachments[msg.idx])
		case "ics":
			return m, m.openICSCmd()
		case "rsvp:a":
			return m, m.sendRSVPCmd(calendar.StatusAccepted)
		case "rsvp:d":
			return m, m.sendRSVPCmd(calendar.StatusDeclined)
		case "rsvp:t":
			return m, m.sendRSVPCmd(calendar.StatusTentative)
		case "draft":
			// Only continue while the user is still in the reader: after q,
			// or with a new compose open, re-entering continueDraft would
			// reset the compose state and open the editor unasked.
			if m.state != stateReading {
				m.status = "Download finished — press E again to continue the draft"
				return m, nil
			}
			return m.continueDraft() // downloads the next missing part, or opens the editor
		}
		return m, nil

	case attachOpenDoneMsg:
		if msg.err != nil {
			m.status = "Attachment error: " + msg.err.Error()
			m.isError = true
		} else if msg.dangerous {
			m.status = "Saved to " + msg.path + " — not auto-opened (" + msg.reason + ")"
			m.isError = true
		} else {
			m.status = "Saved to " + msg.path + " — opening…"
			m.isError = false
		}
		return m, nil

	case emlDownloadedMsg:
		if msg.err != nil {
			m.status = "Download error: " + msg.err.Error()
			m.isError = true
		} else {
			m.status = "Saved EML to " + msg.path
			m.isError = false
		}
		return m, nil

	case rawHeadersMsg:
		if msg.err != nil {
			m.status = "Fetch headers failed: " + msg.err.Error()
			m.isError = true
			return m, nil
		}
		m.openRawHeaders = msg.headers
		if msg.action == "unsubscribe" {
			return m.unsubscribe()
		}
		return m.toggleHeadersView(), nil

	case rsvpDoneMsg:
		if msg.err != nil {
			m.status = "RSVP send failed: " + msg.err.Error()
			m.isError = true
		} else {
			m.status = "RSVP sent: " + strings.ToLower(string(msg.status))
			m.isError = false
		}
		return m, nil

	case icsOpenedMsg:
		if msg.err != nil {
			m.status = "Open .ics failed: " + msg.err.Error()
			m.isError = true
		} else {
			m.status = "Opened " + msg.path
			m.isError = false
		}
		return m, nil

	case saveDraftDoneMsg:
		if msg.err != nil {
			m.status = "Draft error: " + msg.err.Error()
			m.isError = true
			m.requeue = requeueRef{} // original draft/queued copy stays valid
			return m, nil
		}
		m.attachments = nil
		m.pendingSend = nil
		m.state = stateInbox
		m.status = "Saved to Drafts."
		m.isError = false
		// New draft safely stored — remove the superseded original
		// (previous draft version, or the queued copy it was continued from).
		if m.requeue.uid != 0 {
			r := m.requeue
			m.requeue = requeueRef{}
			m.status = "Saved to Drafts (replaced the previous version)."
			return m, m.cleanupRequeuedCmd(r)
		}
		return m, nil

	case clipboardDoneMsg:
		if msg.err != nil {
			m.status = "Copy failed: " + msg.err.Error()
			m.isError = true
		} else {
			m.status = "Copied to clipboard: " + msg.text
			m.isError = false
		}
		return m, nil

	case scheduleDoneMsg:
		m.sending = false
		if msg.err != nil {
			m.status = "Send later error: " + msg.err.Error()
			m.isError = true
			if m.pendingSend != nil {
				m.state = statePresend
			} else {
				m.requeue = requeueRef{} // original queued copy stays valid
			}
			return m, nil
		}
		if m.pendingSend != nil {
			m.harvestTypedRecipients(m.pendingSend.to, m.pendingSend.cc, m.pendingSend.bcc)
		}
		m.attachments = nil
		m.pendingSend = nil
		m.pendingIsReply = false
		if m.cfg != nil && m.cfg.Folders.Scheduled != "" {
			delete(m.folderCache, cacheKey(m.activeAccountName(), m.cfg.Folders.Scheduled))
		}
		m.state = stateInbox
		m.status = fmt.Sprintf("Scheduled for %s — delivered by the headless daemon (gc to review, delete to cancel).", msg.at.Format("Mon 2006-01-02 15:04"))
		m.isError = false
		// Replacement stored — now (and only now) remove the superseded copy.
		if m.requeue.uid != 0 {
			r := m.requeue
			m.requeue = requeueRef{}
			m.status += " Replaced the previous schedule."
			return m, m.cleanupRequeuedCmd(r)
		}
		return m, nil

	case overdueScheduledMsg:
		if msg.count > 0 {
			m.status = fmt.Sprintf("⚠ %d send-later email(s) OVERDUE in Scheduled — is the headless daemon running? (gc to review)", msg.count)
			m.isError = true
		}
		return m, nil

	case requeueCleanupDoneMsg:
		if msg.err != nil {
			m.status = fmt.Sprintf("Stored, but the OLD copy in %s could not be removed — delete it manually (a queued copy would also be delivered): %s", msg.folder, msg.err.Error())
			m.isError = true
			return m, nil
		}
		// Refresh if the user is looking at the folder the old copy left.
		if m.state == stateInbox && m.activeFolder() == msg.folder {
			m.loading = true
			m.refreshing = false
			return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
		}
		return m, nil

	case screenDoneMsg:
		m.loading = false
		if msg.err != nil {
			m.status = msg.err.Error()
			m.isError = true
			return m, nil
		}
		m.status = "Done."
		m.isError = false
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))

	case toggleSeenDoneMsg:
		// The flags were flipped when n was pressed; release the pending
		// state and revert only what never reached the server.
		for i, op := range msg.ops {
			delete(m.pendingSeen, removalKey{account: msg.account, folder: op.folder, uid: op.uid})
			if i >= msg.done && msg.account == m.activeAccountName() {
				m.setSeenLocal(op.folder, op.uid, !op.seen)
			}
		}
		if msg.err != nil {
			m.status = msg.err.Error()
			m.isError = true
		}
		return m, m.applyFilter()

	case tagsDoneMsg:
		// Chips flipped at toggle time; release the pending overlay and
		// write the registry through — or revert what never reached the
		// server. Runs even when the picker was closed before completion:
		// the toggle itself must always be finished.
		return m.handleTagsDone(msg)

	case tagDeleteDoneMsg:
		// Server-wide purge (D in the picker) finished: forget the tag
		// locally only now — see handleTagDeleteDone.
		return m.handleTagDeleteDone(msg)

	case noteEditorDoneMsg:
		// $EDITOR closed on a note: local copy first, sidecar APPEND behind
		// the list — see handleNoteEditorDone.
		return m.handleNoteEditorDone(msg)
	case noteSavedMsg:
		return m.handleNoteSaved(msg)
	case notesLoadedMsg:
		// Server notes arrived (startup / account switch / bg sync): merge
		// into the local copy, server wins per Message-ID.
		return m.handleNotesLoaded(msg)

	case keywordTestDoneMsg:
		return m.handleKeywordTestDone(msg)

	case markAsReadTimerMsg:
		// Timer fired - mark email as read if user is still viewing it
		if m.state == stateReading && m.markAsReadUID == msg.uid && m.markAsReadFolder == msg.folder {
			// Still viewing the same email - mark it as read
			safeGo(func() { _ = m.imapCli().MarkSeen(nil, msg.folder, msg.uid) })
			// Update local state immediately
			for i := range m.emails {
				if m.emails[i].UID == msg.uid && m.emails[i].Folder == msg.folder {
					m.emails[i].Seen = true
					break
				}
			}
			// Clear timer state
			m.markAsReadUID = 0
			m.markAsReadFolder = ""
			return m, m.applyFilter()
		}
		// User navigated away - ignore timer
		return m, nil

	case imapSearchResultMsg:
		return m.handleIMAPSearchResult(msg)

	case everythingResultMsg:
		return m.handleEverythingResult(msg)

	case conversationResultMsg:
		return m.handleConversationResult(msg)

	case mergeResultMsg:
		return m.handleMergeResult(msg)

	case senderResultMsg:
		return m.handleSenderResult(msg)

	case batchDoneMsg:
		// optimistic: the initiating key (x/A/B/M*/I/O/F/P/$) already removed
		// the rows and kept the list visible. Handlers that still hide the
		// list (U undo, X, toggle-seen, delete-all, …) keep the spinner reload.
		// A tagged message (removed keys) is optimistic even when another
		// operation's spinner (body fetch, T, …) happens to run.
		optimistic := len(msg.removed) > 0 || !m.loading
		if !optimistic {
			m.loading = false // the spinner was this operation's
		}
		m.bulkProgress = nil
		if !optimistic {
			// The optimistic path already cleared marks at keypress; marks
			// made since then are the user's next selection.
			m.markedUIDs = make(map[uint32]bool)
		}
		m.releasePending(msg.removed, msg.err != nil)
		if msg.err != nil {
			// Include partial undo info so user can reverse already-moved emails.
			if len(msg.undo) > 0 {
				m.undoStack = append(m.undoStack, msg.undo)
				if len(m.undoStack) > maxUndoStack {
					m.undoStack = m.undoStack[len(m.undoStack)-maxUndoStack:]
				}
			}
			// The server is the source of truth after any failure: never trust
			// the optimistic removal past an error — full reload. A synthetic
			// view cannot be reloaded (its load result is dropped), so leave
			// it and reload the tab folder underneath.
			if m.inSyntheticView() {
				m.leaveSyntheticView()
			}
			m.status = msg.err.Error()
			m.isError = true
			m.loading = true
			m.refreshing = false
			return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
		}
		if len(msg.undo) > 0 {
			m.undoStack = append(m.undoStack, msg.undo)
			if len(m.undoStack) > maxUndoStack {
				m.undoStack = m.undoStack[len(m.undoStack)-maxUndoStack:]
			}
		}
		if optimistic {
			m.status = "Moved."
			m.isError = false
			return m, m.refreshActiveFolderCmd()
		}
		m.status = "Done."
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))

	case moveDoneMsg:
		m.loading = false
		if msg.err != nil {
			m.status = msg.err.Error()
			m.isError = true
			return m, nil
		}
		if len(msg.undo) > 0 {
			m.undoStack = append(m.undoStack, msg.undo)
			if len(m.undoStack) > maxUndoStack {
				m.undoStack = m.undoStack[len(m.undoStack)-maxUndoStack:]
			}
		}
		m.status = "Moved."
		m.isError = false
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))

	case undoDoneMsg:
		m.loading = false
		m.status = "Undone."
		m.isError = false
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))

	case spyScanProgressMsg:
		// Merge results into maps on the main goroutine (no concurrency).
		for _, k := range msg.spyKeys {
			m.spyPixelKeys[k] = true
		}
		for _, k := range msg.scannedKeys {
			m.spyScannedKeys[k] = true
		}
		if msg.err != nil {
			m.status = "Spy scan error: " + msg.err.Error()
			m.isError = true
		} else if msg.done && msg.total == 0 {
			m.status = "Spy scan: all emails already scanned"
			m.isError = false
		} else if msg.done {
			m.status = fmt.Sprintf("Spy scan complete: %d/%d emails had tracking pixels", msg.found, msg.scanned)
			m.isError = false
		}
		// Save cache and rebuild inbox on the main goroutine.
		if len(msg.scannedKeys) > 0 {
			// Copy under the main goroutine — see comment in bodyLoadedMsg.
			spy := copyMap(m.spyPixelKeys)
			scn := copyMap(m.spyScannedKeys)
			safeGo(func() { saveSpyPixelCache(spy, scn) })
		}
		return m, m.applyFilter()

	case deepScreenCountMsg:
		if err := m.validateScreenerSafety(); err != nil {
			m.loading = false
			m.status = err.Error()
			m.isError = true
			return m, nil
		}
		// Phase 1 done: we know how many emails exist. Show count and kick off phase 2.
		m.status = fmt.Sprintf("Screen-all: found %d emails — fetching headers in batches…", msg.total)
		return m, tea.Batch(m.spinner.Tick, m.deepScreenClassifyCmd(nil, msg.uids, msg.total))

	case deepScreenBatchMsg:
		// One batch done — show progress, kick off next batch or classify.
		fetched := len(msg.emails)
		if len(msg.remaining) > 0 {
			m.status = fmt.Sprintf("Screen-all: fetched %d/%d emails…", fetched, msg.total)
			return m, tea.Batch(m.spinner.Tick, m.deepScreenClassifyCmd(msg.emails, msg.remaining, msg.total))
		}
		// All batches done — classify in-memory (O(1) map lookups), after
		// picking up list changes made by other instances since startup.
		_, _ = m.screener.Refresh()
		inboxFolder := m.cfg.Folders.Inbox
		var moves []autoScreenMove
		for i := range msg.emails {
			e := &msg.emails[i]
			cat := m.screener.Classify(e.From)
			var dst string
			switch cat {
			case screener.CategorySpam:
				dst = m.cfg.Folders.Spam
			case screener.CategoryScreenedOut:
				dst = m.cfg.Folders.ScreenedOut
			case screener.CategoryFeed:
				dst = m.cfg.Folders.Feed
			case screener.CategoryPaperTrail:
				dst = m.cfg.Folders.PaperTrail
			case screener.CategoryToScreen:
				dst = m.cfg.Folders.ToScreen
			}
			if dst != "" && dst != inboxFolder {
				moves = append(moves, autoScreenMove{email: e, dst: dst})
			}
		}
		m.loading = false
		if len(moves) == 0 {
			m.status = fmt.Sprintf("Screen-all: all %d inbox emails already classified.", msg.total)
			return m, nil
		}
		counts := map[string]int{}
		for _, mv := range moves {
			counts[mv.dst]++
		}
		summary := fmt.Sprintf("Screen-all: %d/%d email(s) to move:", len(moves), msg.total)
		for dst, n := range counts {
			summary += fmt.Sprintf(" %d→%s", n, dst)
		}
		summary += "  · y to apply, n to cancel"
		m.pendingMoves = moves
		m.status = summary
		return m, nil

	case deepScreenReadyMsg:
		m.loading = false
		if len(msg.moves) == 0 {
			m.status = fmt.Sprintf("Deep screen: all %d inbox emails already classified.", msg.total)
			return m, nil
		}
		counts := map[string]int{}
		for _, mv := range msg.moves {
			counts[mv.dst]++
		}
		summary := fmt.Sprintf("Deep screen %d/%d email(s):", len(msg.moves), msg.total)
		for dst, n := range counts {
			summary += fmt.Sprintf(" %d→%s", n, dst)
		}
		summary += "  · y to apply, n to cancel"
		m.pendingMoves = msg.moves
		m.status = summary
		return m, nil

	case resetToScreenReadyMsg:
		if len(msg.uids) == 0 {
			m.loading = false
			m.status = "ToScreen is already empty."
			return m, nil
		}
		m.loading = false
		m.pendingResetUIDs = msg.uids
		m.status = fmt.Sprintf("Move %d email(s) from ToScreen → Inbox?  · y to apply, n to cancel", len(msg.uids))
		return m, nil

	case autoScreenDoneMsg:
		// optimistic: the Inbox-load auto-screen already removed the rows.
		// The y-confirmed :screen / S path still hides the list and keeps
		// the spinner reload.
		optimistic := len(msg.removed) > 0 || !m.loading
		if !optimistic {
			m.loading = false // the spinner was this operation's
		}
		m.bulkProgress = nil
		m.releasePending(msg.removed, msg.err != nil)
		if msg.err != nil {
			if m.inSyntheticView() { // see batchDoneMsg
				m.leaveSyntheticView()
			}
			m.skipAutoScreenOnce = true // the reload below must not retry at once
			m.status = fmt.Sprintf("Screening stopped after %d: %s", msg.moved, msg.err)
			m.isError = true
			m.loading = true
			m.refreshing = false
			return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
		}
		m.status = fmt.Sprintf("Screened %d email(s).", msg.moved)
		m.isError = false
		if optimistic {
			return m, m.refreshActiveFolderCmd()
		}
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))

	case bgSyncTickMsg:
		// Skip if a background sync is already in progress to prevent pileup.
		if m.bgSyncInProgress {
			return m, m.scheduleBgSync() // just reschedule the next tick
		}
		// Fire background inbox fetch; reschedule next tick in parallel.
		// Also poll any extra notification folders (e.g. PaperTrail, Feed)
		// so VIP mail screened out of Inbox by the daemon still notifies.
		m.bgSyncInProgress = true
		cmds := []tea.Cmd{m.bgFetchInboxCmd(), m.scheduleBgSync(), m.checkOverdueScheduledCmd(), m.fetchNotesCmd()}
		for _, f := range m.vipNotifyFolders() {
			cmds = append(cmds, m.bgFetchVipFolderCmd(f))
		}
		return m, tea.Batch(cmds...)

	case bgInboxFetchedMsg:
		// Keep bgSyncInProgress set until the entire fetch-and-screen cycle completes.
		// Clear it only on early-exit paths where no follow-up work is scheduled.
		if msg.emails == nil {
			// Error case (network down, etc.) - silently skip until next tick
			m.bgSyncInProgress = false
			return m, nil
		}
		if m.folderCache == nil {
			m.folderCache = make(map[string]folderSnapshot)
		}
		msg.emails = m.withPendingTags(msg.account, m.withPendingSeen(msg.account, m.withoutPending(msg.account, msg.emails)))
		// Cache a copy: a cache-hit Tab sorts the snapshot in place, and the
		// screener below classifies msg.emails. Rows the screener is about
		// to MOVE are left out, so a Tab to Inbox never shows them.
		cacheInbox := func(moves []autoScreenMove) {
			moving := make(map[uint32]bool, len(moves))
			for _, mv := range moves {
				moving[mv.email.UID] = true
			}
			kept := make([]imap.Email, 0, len(msg.emails))
			for _, e := range msg.emails {
				if !moving[e.UID] {
					kept = append(kept, e)
				}
			}
			m.folderCache[cacheKey(msg.account, m.cfg.Folders.Inbox)] = folderSnapshot{emails: kept, fetchedAt: time.Now()}
		}
		// The UIDs belong to msg.account; the MOVEs below would run on the
		// account active now. If the user switched accounts mid-sync, skip
		// this cycle — the next tick re-fetches for the new account.
		if msg.account != "" && msg.account != m.activeAccountName() {
			cacheInbox(nil)
			m.bgSyncInProgress = false
			return m, nil
		}
		// Same guards as the Inbox load: auto_screen_on_load = false disables
		// screening, and empty lists pause it (a fresh install must not move
		// the whole Inbox to ToScreen on the first tick).
		if !m.cfg.UI.AutoScreen() || m.screener.IsEmpty() {
			cacheInbox(nil)
			m.maybeNotifyInbox(m.cfg.Folders.Inbox, msg.emails, nil) // nothing moves: dst is Inbox
			m.bgSyncInProgress = false
			return m, nil
		}
		if err := m.validateScreenerSafety(); err != nil {
			cacheInbox(nil)
			m.status = err.Error()
			m.isError = true
			m.bgSyncInProgress = false
			return m, nil
		}
		moves := m.classifyForScreen(msg.emails)
		cacheInbox(moves)
		m.maybeNotifyInbox(m.cfg.Folders.Inbox, msg.emails, moves)
		if len(moves) == 0 {
			// No moves needed - background sync is complete
			m.bgSyncInProgress = false
			return m, nil
		}
		// bgSyncInProgress stays set - will be cleared in bgScreenDoneMsg
		return m, m.bgExecAutoScreenCmd(moves)

	case folderPrefetchedMsg:
		if msg.emails != nil {
			if m.folderCache == nil {
				m.folderCache = make(map[string]folderSnapshot)
			}
			if _, already := m.folderCache[cacheKey(msg.account, msg.folder)]; !already {
				// Same overlays as a user-driven load: a prefetch that started
				// before an in-flight MOVE or n toggle must not resurrect the row
				// or the old flag.
				emails := m.withPendingTags(msg.account, m.withPendingSeen(msg.account, m.withoutPending(msg.account, msg.emails)))
				m.folderCache[cacheKey(msg.account, msg.folder)] = folderSnapshot{emails: emails, fetchedAt: time.Now()}
			}
		}
		return m, m.prefetchFoldersCmd(msg.remaining)

	case bgVipFolderFetchedMsg:
		if msg.emails == nil {
			return m, nil // transient error; next tick retries
		}
		m.maybeNotifyInbox(msg.folder, msg.emails, nil)
		return m, nil

	case bgScreenDoneMsg:
		// Background sync cycle complete - clear the guard flag
		m.bgSyncInProgress = false
		if msg.moved > 0 {
			if msg.moved < msg.total {
				m.status = fmt.Sprintf("Background sync: screened %d/%d — press R to retry", msg.moved, msg.total)
				m.isError = true
			}
			// Refresh the visible folder so the user sees the clean result.
			return m, m.refreshActiveFolderCmd()
		}
		return m, nil

	case errMsg:
		m.loading = false
		m.refreshing = false
		m.status = msg.err.Error()
		m.isError = true
		return m, nil

	case moreEmailsLoadedMsg:
		// Only the visible folder of the active account appends; a stale
		// page for another folder is dropped (its list may be reloaded by
		// now) but still ends the in-flight state so load-more stays usable.
		m.loadingMore = false
		if msg.folder != m.activeFolder() || (msg.account != "" && msg.account != m.activeAccountName()) {
			return m, nil
		}
		if msg.err != nil {
			m.status = msg.err.Error()
			m.isError = true
			return m, nil
		}
		key := cacheKey(msg.account, msg.folder)
		have := make(map[uint32]bool, len(m.emails))
		for _, e := range m.emails {
			have[e.UID] = true
		}
		fresh := m.withPendingSeen(msg.account, m.withoutPending(msg.account, msg.emails))
		added := 0
		for _, e := range fresh {
			if have[e.UID] {
				continue // arrived between the two fetches, already listed
			}
			have[e.UID] = true
			m.emails = append(m.emails, e)
			added++
		}
		if m.folderWindow == nil {
			m.folderWindow = make(map[string]int)
		}
		if m.folderComplete == nil {
			m.folderComplete = make(map[string]bool)
		}
		m.folderWindow[key] = len(m.emails)
		if len(msg.emails) < m.cfg.UI.InboxCount {
			m.folderComplete[key] = true
		}
		if m.folderCache == nil {
			m.folderCache = make(map[string]folderSnapshot)
		}
		m.folderCache[key] = folderSnapshot{emails: append([]imap.Email(nil), m.emails...), fetchedAt: time.Now()}
		m.harvestContacts(fresh)
		m.applySenderRules(fresh)
		prevCursor := selectedEmail(m.inbox)
		sortCmd := m.sortEmails()
		m.reselectEmail(prevCursor)
		if m.folderComplete[key] {
			m.status = fmt.Sprintf("All %d emails loaded", len(m.emails))
		} else {
			m.status = fmt.Sprintf("Loaded %d more · %d emails", added, len(m.emails))
		}
		m.isError = false
		return m, sortCmd

	case folderErrMsg:
		// A failure for another folder/account is stale: the visible folder's
		// own fetch owns the spinner/↻.
		if msg.folder != m.activeFolder() || (msg.account != "" && msg.account != m.activeAccountName()) {
			return m, nil
		}
		wasLoading := m.loading
		m.loading = false
		m.refreshing = false
		m.status = msg.err.Error()
		m.isError = true
		if wasLoading && !m.inSyntheticView() {
			// The rows behind the spinner may belong to the previous folder:
			// show this folder's snapshot, or nothing.
			m.emails = nil
			if snap, ok := m.folderCache[cacheKey(m.activeAccountName(), msg.folder)]; ok && m.cfg.UI.InstantSwitch() {
				m.emails = snap.emails
			}
			m.markedUIDs = make(map[uint32]bool)
			return m, m.sortEmails()
		}
		return m, nil

	case editorDoneMsg:
		// pendingIsReply stays set across the whole compose session so that
		// re-edit (e), spell check (s), and AI handoff (i) from pre-send —
		// which fire editorDoneMsg again — keep the \Answered tracking and
		// threading headers. It is cleared only when the session ends:
		// abort/error/empty here, send, or discard.
		isReply := m.pendingIsReply
		if msg.err != nil {
			m.pendingIsReply = false
			m.requeue = requeueRef{}
			m.attachments = nil
			m.status = msg.err.Error()
			m.isError = true
			m.state = stateInbox
			return m, nil
		}
		if msg.aborted || strings.TrimSpace(msg.body) == "" {
			// Do not drop the session: a ZZ without edits or a :q! at the
			// wrong moment used to send the user straight back to the inbox,
			// with the message recoverable only via :recover. Ask first; "n"
			// reopens the editor on the file as it was, "y" discards.
			m.reopenEditor = true
			m.reopenRaw = msg.body
			m.pendingDiscard = true
			m.isError = true
			if msg.aborted {
				m.status = "Editor closed without changes. Discard unsent message?  · y discard, n reopen editor"
			} else {
				m.status = "Editor closed with an empty body. Discard unsent message?  · y discard, n reopen editor"
			}
			m.state = stateCompose
			return m, nil
		}
		// Strip editor header hints and extract [attach] lines.
		// [html-signature] marker is NOT extracted yet — keep it in body for preview.
		// The editor body is the source of truth: re-opening the editor (re-edit,
		// spell-check, AI handoff, continueDraft) re-injects existing attachments
		// as [attach] lines via appendAttachments, so a replace here is correct —
		// append would duplicate them.
		parsed := editor.ParseHeadersStrict(msg.body)
		invalidHeaders := msg.invalidHeaders
		if len(invalidHeaders) == 0 && len(parsed.InvalidLines) > 0 {
			invalidHeaders = parsed.InvalidLines
		}
		inlineAttach, cleanBody := extractInlineAttachments(stripPrelude(msg.body))
		validAttach, skippedAttach := filterValidAttachments(inlineAttach)
		m.attachments = validAttach
		invalidFrom := m.applyEditedFrom(msg.from)

		// Go to pre-send review instead of sending immediately.
		// auto_bcc was already pre-populated into the initial compose/reply/forward
		// prelude, so deleting the `# [neomd: bcc: ...]` line in the editor omits
		// it for this email instead of silently re-adding it here.
		m.pendingSend = &pendingSendData{
			to: msg.to, cc: msg.cc, bcc: msg.bcc,
			subject: msg.subject, body: cleanBody,
			invalidHeaders: invalidHeaders,
			invalidFrom:    invalidFrom,
		}
		// Track original email for \Answered flag (replies only, not forwards/new).
		if m.openEmail != nil && isReply {
			m.pendingSend.replyToUID = m.openEmail.UID
			m.pendingSend.replyToFolder = m.openEmail.Folder
			m.pendingSend.replyToAccount = m.activeAccount().Name
			// Populate threading headers for proper email conversation threading
			m.pendingSend.inReplyTo = m.openEmail.MessageID
			// Build References chain: use existing References or fall back to InReplyTo
			if m.openEmail.References != "" {
				m.pendingSend.references = m.openEmail.References
			} else if m.openEmail.InReplyTo != "" {
				// Fall back to InReplyTo if References not available
				m.pendingSend.references = m.openEmail.InReplyTo
			}
		}
		m.state = statePresend
		if v := m.validatePendingSend(m.pendingSend); v.HasErrors() {
			m.status = "Cannot send: " + v.Summary()
			m.isError = true
		} else if len(skippedAttach) > 0 {
			m.status = fmt.Sprintf("⚠ Skipped %d invalid attachment path(s) (not a regular file): %s", len(skippedAttach), strings.Join(skippedAttach, ", "))
			m.isError = true
		} else {
			m.status = ""
			m.isError = false
		}
		return m, nil

	case attachPickDoneMsg:
		validPicked, skippedPicked := filterValidAttachments(msg.paths)
		m.attachments = append(m.attachments, validPicked...)
		if len(validPicked) > 0 {
			writeAttachLastDir(config.AttachLastDirPath(), validPicked[len(validPicked)-1])
		}
		switch {
		case len(skippedPicked) > 0:
			m.status = fmt.Sprintf("⚠ Skipped %d invalid path(s): %s", len(skippedPicked), strings.Join(skippedPicked, ", "))
			m.isError = true
		case len(validPicked) > 0:
			m.status = fmt.Sprintf("Attached %d file(s).", len(validPicked))
		}
		return m, nil

	case tea.KeyMsg:
		// ? opens/closes help — but only from states without active text input.
		// stateCompose feeds keys into a textinput where the user must be able
		// to type "?" verbatim (To/CC/BCC/Subject fields). Other states either
		// use single-letter command keys (Inbox, Reading, Presend, Reaction)
		// or are dismissed by any key (Welcome) — safe to intercept there.
		if msg.String() == "?" && m.state != stateCompose && !(m.state == statePresend && m.sending) {
			if m.state == stateHelp {
				m.state = m.prevState
			} else {
				m.prevState = m.state
				m.helpSearch = ""
				m.helpSearchActive = false
				m.helpScroll = 0
				m.state = stateHelp
			}
			return m, nil
		}
		switch m.state {
		case stateInbox:
			return m.updateInbox(msg)
		case stateReading:
			return m.updateReader(msg)
		case stateCompose:
			return m.updateCompose(msg)
		case statePresend:
			return m.updatePresend(msg)
		case stateHelp:
			return m.updateHelp(msg)
		case stateWelcome:
			// Any key dismisses the welcome popup
			m.state = stateInbox
			return m, nil
		case stateReaction:
			return m.updateReaction(msg)
		case stateContacts:
			return m.updateContacts(msg)
		case stateTags:
			return m.updateTags(msg)
		case stateNote:
			return m.updateNote(msg)
		case stateKeywordTest:
			return m.updateKeywordTest(msg)
		}
	}

	return m, nil
}

func (m Model) updateInbox(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// ── Vim-style ":" command line ──────────────────────────────────
	if m.cmdMode {
		switch key {
		case "esc":
			m.cmdMode = false
			m.cmdText = ""
			m.cmdHistI = -1
			m.cmdTabI = 0
			m.cmdTabBase = ""
		case "enter":
			m.cmdMode = false
			m.cmdHistI = -1
			m.cmdTabI = 0
			m.cmdTabBase = ""
			input := strings.TrimSpace(m.cmdText)
			m.cmdText = ""
			if input != "" {
				m.cmdHistory = addCmdHistory(m.cmdHistory, input)
				// Snapshot before launching: addCmdHistory returns a fresh
				// slice, but future calls in this goroutine could grow it
				// while the writer is still serialising — pass a copy.
				hist := append([]string(nil), m.cmdHistory...)
				path := config.HistoryPath()
				safeGo(func() { saveCmdHistory(path, hist) })
			}
			word, args := splitCmdInput(input)
			if cmd := matchCmd(word); cmd != nil {
				if cmd.runArgs != nil {
					return cmd.runArgs(&m, args)
				}
				result, c := cmd.run(&m)
				return result, c
			}
			if input != "" {
				m.status = "Unknown command: " + input
				m.isError = true
			}
		case "up":
			if len(m.cmdHistory) > 0 {
				m.cmdHistI++
				if m.cmdHistI >= len(m.cmdHistory) {
					m.cmdHistI = len(m.cmdHistory) - 1
				}
				m.cmdText = m.cmdHistory[m.cmdHistI]
				m.cmdTabI = 0
				m.cmdTabBase = ""
			}
		case "down":
			if m.cmdHistI > 0 {
				m.cmdHistI--
				m.cmdText = m.cmdHistory[m.cmdHistI]
			} else {
				m.cmdHistI = -1
				m.cmdText = ""
			}
			m.cmdTabI = 0
			m.cmdTabBase = ""
		case "backspace", "ctrl+h":
			runes := []rune(m.cmdText)
			if len(runes) > 0 {
				m.cmdText = string(runes[:len(runes)-1])
			}
			m.cmdTabI = 0
			m.cmdTabBase = ""
			m.cmdHistI = -1
		case "right": // accept ghost completion (first match)
			if strings.Contains(strings.TrimSpace(m.cmdText), " ") {
				break // an argument was typed (":merge Bounces") — nothing to complete
			}
			if first := matchCmd(m.cmdText); first != nil {
				m.cmdText = first.name
				m.cmdTabI = 0
				m.cmdTabBase = ""
			}
		case "tab", "ctrl+n": // cycle forward through completions
			if m.cmdTabI == 0 {
				m.cmdTabBase = m.cmdText
			}
			if titles := m.titleCompletions(m.cmdTabBase); len(titles) > 0 {
				m.cmdText = titles[m.cmdTabI%len(titles)]
				m.cmdTabI++
				break
			}
			matches := matchCmds(m.cmdText)
			if len(matches) > 0 {
				m.cmdText = matches[m.cmdTabI%len(matches)].name
				m.cmdTabI++
			}
		case "ctrl+p": // cycle backward through completions
			if m.cmdTabI == 0 {
				m.cmdTabBase = m.cmdText
			}
			if titles := m.titleCompletions(m.cmdTabBase); len(titles) > 0 {
				m.cmdTabI = (m.cmdTabI - 2 + len(titles)) % len(titles)
				m.cmdText = titles[m.cmdTabI]
				m.cmdTabI++
				break
			}
			if strings.Contains(strings.TrimSpace(m.cmdTabBase), " ") {
				break // typed title with no completion — keep what the user wrote
			}
			matches := matchCmds(m.cmdText)
			if len(matches) > 0 {
				m.cmdTabI = (m.cmdTabI - 2 + len(matches)) % len(matches)
				m.cmdText = matches[m.cmdTabI].name
				m.cmdTabI++
			}
		default:
			// One rune, not one byte: merge titles may contain umlauts and
			// other non-ASCII characters. Special keys ("enter", "ctrl+p", …)
			// are always multi-rune and stay out of this branch.
			if len([]rune(key)) == 1 {
				m.cmdText += key
				m.cmdTabI = 0 // reset cycle on new input
				m.cmdTabBase = ""
				m.cmdHistI = -1
			}
		}
		return m, nil
	}

	// ── Running server search: esc / ctrl+c cancel it (ctrl+c does not quit) ──
	if m.imapSearchCancel != nil && (key == "esc" || key == "ctrl+c") {
		m.cancelIMAPSearch()
		return m, nil
	}

	// ── IMAP server-side search mode ────────────────────────────────
	if m.imapSearchActive {
		mm, cmd, consumed := m.updateIMAPSearch(key)
		if consumed {
			return mm, cmd
		}
	}

	// ── Our own filter mode ─────────────────────────────────────────
	// When active, consume all keys for text input; no inbox commands fire.
	if m.filterActive {
		switch key {
		case "esc":
			m.filterActive = false
			m.filterText = ""
			return m, m.applyFilter()
		case "enter":
			m.filterActive = false // commit filter, keep results
			return m, nil
		case "backspace", "ctrl+h":
			runes := []rune(m.filterText)
			if len(runes) > 0 {
				m.filterText = string(runes[:len(runes)-1])
			}
			return m, m.applyFilter()
		default:
			if len(key) == 1 {
				m.filterText += key
				return m, m.applyFilter()
			}
		}
		return m, nil
	}

	// Handle pending chord prefix (g or M) — consume the second key
	if m.pendingKey != "" {
		prefix := m.pendingKey
		m.pendingKey = ""
		m.status = ""
		m.isError = false
		return m.handleChord(prefix, key)
	}

	// Clear pending confirmations on any key except y/n
	if key != "y" && key != "n" {
		m.pendingMoves = nil
		m.pendingResetUIDs = nil
		m.pendingDeleteAll = nil
		m.pendingDomainOp = nil
		m.pendingUnmerge = ""
	}
	m.status = ""
	m.isError = false

	// Keymap dispatch: the pressed key resolves to an action per context
	// ([keys.<context>] overrides over the built-in defaults). Keys the
	// registry does not bind (movement, pagination) fall through to the
	// bubbles list below, exactly as before.
	action, _ := m.keymapOr().Match(CtxInbox, key)
	switch {
	case action == actQuit:
		return m, tea.Quit

	case action == actGoBack: // h = "back" like in the reader; falls through to the list (page up) when nothing is open
		if len(m.markedUIDs) > 0 { // clear all marks (was ctrl+u, now vim page-up)
			m.markedUIDs = make(map[uint32]bool)
			return m, m.applyFilter()
		}
		if m.filterText != "" || m.showUnreadOnly || len(m.tags.active) > 0 {
			m.filterActive = false
			m.filterText = ""
			m.showUnreadOnly = false
			m.tags.active = nil
			return m, m.applyFilter()
		}
		if m.imapSearchResults {
			m.imapSearchResults = false
			m.imapSearchText = ""
			m.offTabFolder = ""
			m.loading = true
			m.refreshing = false
			return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
		}
		if m.offTabFolder != "" {
			m.offTabFolder = ""
			// If we have a pending search query, restore search results instead of activeFolder
			if m.imapSearchText != "" {
				return m, m.startIMAPSearch(m.imapSearchText)
			}
			m.loading = true
			m.refreshing = false
			return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
		}

	// ── Chord prefixes ──────────────────────────────────────────────
	case action == actDelete:
		targets := m.targetEmails()
		if len(targets) == 0 {
			return m, nil
		}
		m.bulkProgress = m.newBulkOp("Deleting", len(targets))
		m.status, m.isError = "Deleting…", false
		return m, tea.Batch(m.optimisticRemove(targets, m.batchMoveCmd(targets, m.cfg.Folders.Trash)), m.spinner.Tick)

	case action == actDeleteForever: // permanent delete (marked or cursor) — only in Trash
		if m.activeFolder() != m.cfg.Folders.Trash {
			m.status = "X only works in Trash. Use x to move to Trash first."
			m.isError = true
			return m, nil
		}
		targets := m.targetEmails()
		if len(targets) == 0 {
			return m, nil
		}
		var uids []uint32
		for _, e := range targets {
			uids = append(uids, e.UID)
		}
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.deleteAllExecCmd(m.cfg.Folders.Trash, uids))

	case action == actUndo: // undo last move/delete
		if m.pendingBatches > 0 {
			// The running move's undo entry is not pushed yet; undoing now
			// would reverse the PREVIOUS operation.
			m.status = "Move still in progress — wait for ↻ then undo"
			m.isError = false
			return m, nil
		}
		if len(m.undoStack) == 0 {
			m.status = "Nothing to undo."
			return m, nil
		}
		last := m.undoStack[len(m.undoStack)-1]
		m.undoStack = m.undoStack[:len(m.undoStack)-1]
		keep, skipped := undoableMoves(last)
		if len(keep) == 0 {
			m.status = fmt.Sprintf("Cannot undo: the server gave no destination UID for %d move(s) — find them in the target folder and move them back with M.", skipped)
			m.isError = true
			return m, nil
		}
		if skipped > 0 {
			m.status = fmt.Sprintf("Undoing %d move(s); %d skipped (no destination UID from server).", len(keep), skipped)
		}
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.undoMovesCmd(keep))

	// ── Screener actions — operate on marked emails or cursor email ──
	case action == actScreenApprove, action == actScreenBlock, action == actScreenFeed, action == actScreenPapertrail, action == actScreenSpam:
		targets := m.targetEmails()
		if len(targets) == 0 {
			return m, nil
		}
		m.bulkProgress = m.newBulkOp("Screening", len(targets))
		screenCmd := m.batchScreenerCmd(targets, key) // built BEFORE the list changes: it reads m.markedUIDs
		toRemove := targets
		if len(targets) == 1 && len(m.markedUIDs) == 0 && targets[0].Folder == m.cfg.Folders.ToScreen {
			toRemove = m.sameSenderIn(targets[0], m.cfg.Folders.ToScreen)
		}
		// Rows already in the target folder get the list write but no MOVE
		// (batchScreenerCmd skips dst == src): they stay in the list.
		dst := screenerDst(m.cfg.Folders, key)
		moving := make([]imap.Email, 0, len(toRemove))
		for _, e := range toRemove {
			if e.Folder != dst {
				moving = append(moving, e)
			}
		}
		toRemove = moving
		m.status, m.isError = "Screening…", false
		return m, tea.Batch(m.optimisticRemove(toRemove, screenCmd), m.spinner.Tick)

	// A = archive (pure move, no screener update)
	case action == actArchive:
		targets := m.targetEmails()
		if len(targets) == 0 {
			return m, nil
		}
		m.bulkProgress = m.newBulkOp("Archiving", len(targets))
		m.status, m.isError = "Archiving…", false
		return m, tea.Batch(m.optimisticRemove(targets, m.batchMoveCmd(targets, m.cfg.Folders.Archive)), m.spinner.Tick)

	// B = move to Work/Business (pure move, no screener update)
	case action == actMoveWork:
		if m.cfg.Folders.Work == "" {
			m.status = "Work folder not configured"
			m.isError = true
			return m, nil
		}
		targets := m.targetEmails()
		if len(targets) == 0 {
			return m, nil
		}
		m.bulkProgress = m.newBulkOp("Moving to Work", len(targets))
		m.status, m.isError = "Moving…", false
		return m, tea.Batch(m.optimisticRemove(targets, m.batchMoveCmd(targets, m.cfg.Folders.Work)), m.spinner.Tick)

	// ── Auto-screen dry-run (Inbox only) ────────────────────────────
	case action == actCommandLine:
		m.cmdMode = true
		m.cmdText = ""
		m.cmdHistI = -1
		m.cmdTabI = 0
		m.cmdTabBase = ""
		return m, nil

	case action == actScreenDryRun:
		if !m.onPlainInboxTab() {
			m.status = screenInboxOnlyStatus
			m.isError = true
			return m, nil
		}
		if err := m.validateScreenerSafety(); err != nil {
			m.status = err.Error()
			m.isError = true
			return m, nil
		}
		moves := m.previewAutoScreen()
		if len(moves) == 0 {
			m.status = "Nothing to screen — all senders already classified."
			return m, nil
		}
		counts := map[string]int{}
		for _, mv := range moves {
			counts[mv.dst]++
		}
		summary := fmt.Sprintf("Would move %d email(s):", len(moves))
		for dst, n := range counts {
			summary += fmt.Sprintf(" %d→%s", n, dst)
		}
		summary += "  · y to apply, n to cancel"
		m.pendingMoves = moves
		m.status = summary
		return m, nil

	case key == "y":
		if m.pendingUnmerge != "" {
			title := m.pendingUnmerge
			m.pendingUnmerge = ""
			m.merges.Dissolve(title)
			if err := m.merges.Save(); err != nil {
				m.status = "merges.toml: " + err.Error()
				m.isError = true
				return m, nil
			}
			m.status = fmt.Sprintf("Dissolved merge %q.", title)
			return m, m.applyFilter()
		}
		if m.pendingDomainOp != nil {
			op := m.pendingDomainOp
			m.pendingDomainOp = nil
			return m.execDomainScreen(op)
		}
		if m.pendingDeleteAll != nil {
			p := m.pendingDeleteAll
			m.pendingDeleteAll = nil
			m.isError = false
			m.loading = true
			return m, tea.Batch(m.spinner.Tick, m.deleteAllExecCmd(p.folder, p.uids))
		}
		if len(m.pendingResetUIDs) > 0 {
			uids := m.pendingResetUIDs
			m.pendingResetUIDs = nil
			m.loading = true
			return m, tea.Batch(m.spinner.Tick, m.resetToScreenMoveCmd(uids))
		}
		if len(m.pendingMoves) == 0 {
			break
		}
		moves := m.pendingMoves
		m.pendingMoves = nil
		m.loading = true
		m.bulkProgress = m.newBulkOp("Screening", len(moves))
		return m, tea.Batch(m.spinner.Tick, m.execAutoScreenCmd(moves))

	case key == "n":
		if m.pendingUnmerge != "" {
			m.pendingUnmerge = ""
			m.status = "Cancelled."
			return m, nil
		}
		if m.pendingDomainOp != nil {
			m.pendingDomainOp = nil
			m.status = "Cancelled."
			return m, nil
		}
		if m.pendingDeleteAll != nil || len(m.pendingResetUIDs) > 0 || len(m.pendingMoves) > 0 {
			m.pendingDeleteAll = nil
			m.pendingResetUIDs = nil
			m.pendingMoves = nil
			m.isError = false
			m.status = "Cancelled."
			return m, nil
		}
		// No pending confirmation — toggle read/unread. The flag flips at
		// once (list + cache) and the STORE runs behind the list; a fetch
		// landing meanwhile keeps the pending state, an error reverts it.
		targets := m.targetEmails()
		if len(targets) == 0 {
			break
		}
		single := len(targets) == 1 && len(m.markedUIDs) == 0
		if m.pendingSeen == nil {
			m.pendingSeen = make(map[removalKey]bool)
		}
		account := m.activeAccountName()
		ops := make([]seenOp, len(targets))
		for i, e := range targets {
			ops[i] = seenOp{folder: e.Folder, uid: e.UID, seen: !e.Seen}
			m.pendingSeen[removalKey{account: account, folder: e.Folder, uid: e.UID}] = !e.Seen
			m.setSeenLocal(e.Folder, e.UID, !e.Seen)
		}
		m.markedUIDs = make(map[uint32]bool)
		idx := m.inbox.Index()
		listCmd := m.applyFilter()
		if single && idx+1 < len(m.inbox.Items()) {
			idx++
		}
		m.inbox.Select(idx)
		return m, tea.Batch(listCmd, m.toggleSeenCmd(ops))

	case action == actNextUnread:
		// Jump to next unread email
		current := m.inbox.Index()
		items := m.inbox.Items()
		for i := current + 1; i < len(items); i++ {
			if item, ok := items[i].(emailItem); ok {
				if !item.email.Seen {
					m.inbox.Select(i)
					return m, nil
				}
			}
		}
		// Wrap around to beginning
		for i := 0; i <= current; i++ {
			if item, ok := items[i].(emailItem); ok {
				if !item.email.Seen {
					m.inbox.Select(i)
					return m, nil
				}
			}
		}
		m.status = "No unread emails found."
		return m, nil

	// ── Navigation ──────────────────────────────────────────────────
	case action == actNextFolder:
		m.activeFolderI = (m.activeFolderI + 1) % len(m.folders)
		m.offTabFolder = ""
		m.imapSearchResults = false
		m.imapSearchText = ""
		return m, m.loadActiveFolder()

	case action == actPrevFolder:
		m.activeFolderI = (m.activeFolderI - 1 + len(m.folders)) % len(m.folders)
		m.offTabFolder = ""
		m.imapSearchResults = false
		m.imapSearchText = ""
		return m, m.loadActiveFolder()

	case action == actGoBottom:
		m.inbox.Select(len(m.inbox.Items()) - 1)
		return m, nil

	case action == actPageDown: // ctrl+d: vim half-page habit; reader viewport already accepts it
		next := m.inbox.Index() + m.inboxPageStep()
		if max := len(m.inbox.Items()) - 1; next > max {
			next = max
		}
		if next >= 0 {
			m.inbox.Select(next)
		}
		return m, m.loadMoreIfAtBottom()

	case action == actPageUp: // ctrl+u: vim half-page habit, mirrors ctrl+d
		return m.inboxPageUp()

	case action == actFilter:
		m.filterActive = true
		m.filterText = ""
		return m, m.applyFilter()

	case action == actToggleUnreadOnly:
		// Toggle unread-only filter
		m.showUnreadOnly = !m.showUnreadOnly
		if m.showUnreadOnly {
			m.status = "Showing unread only · Z to show all"
		} else {
			m.status = "Showing all emails"
		}
		return m, m.applyFilter()

	case action == actMarkAllRead: // mark all loaded emails in this folder as read
		cmd := m.markAllSeenCmd()
		if cmd == nil {
			m.status = "All already read."
			return m, nil
		}
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, cmd)

	case action == actSwitchAccount:
		if len(m.clients) > 1 {
			// Skip IMAP-disabled accounts (nil clients).
			for range m.clients {
				m.accountI = (m.accountI + 1) % len(m.clients)
				if m.clients[m.accountI] != nil {
					break
				}
			}
			m.activeFolderI = 0
			m.leaveSyntheticView()
			m.prefetched = false                // warm the new account's tabs too
			setTagAccount(m.activeAccountKey()) // chips and note snippets follow the account
			return m, tea.Batch(m.loadActiveFolder(), m.fetchNotesCmd())
		}

	case action == actCompose:
		m.attachments = nil
		m.state = stateCompose
		m.status = ""
		m.isError = false
		m.compose.reset()
		m.presendFromI = m.defaultFromIndex()
		return m, nil

	case action == actReload:
		m.imapCli().ResetMailboxSelection() // force fresh SELECT to see new messages
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))

	case action == actOpenEmail:
		if _, ok := m.inbox.SelectedItem().(groupHeaderItem); ok {
			return m, m.toggleSelectedGroup() // ToScreen group header: fold/unfold like za
		}
		if it, ok := selectedItem(m.inbox); ok && it.merge != nil {
			m.loading = true
			return m, tea.Batch(m.spinner.Tick, m.fetchMergeCmd(it.merge.title, m.merges.IDs(it.merge.title), it.merge.members))
		}
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchBodyCmd(e))

	case action == actReply:
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		// Pre-select the correct From address before fetching body.
		if idx := m.matchFromForReply(e); idx >= 0 {
			m.presendFromI = idx
		}
		m.pendingReply = true
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchBodyCmd(e))

	case action == actReplyAll:
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		if idx := m.matchFromForReply(e); idx >= 0 {
			m.presendFromI = idx
		}
		m.pendingReplyAll = true
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchBodyCmd(e))

	case action == actReact:
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		if idx := m.matchFromForReply(e); idx >= 0 {
			m.presendFromI = idx
		}
		// Always fetch body first (needed for quoted message in reaction)
		m.pendingReaction = true
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchBodyCmd(e))

	case action == actForward:
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		m.pendingForward = true
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchBodyCmd(e))

	case action == actThread:
		if it, ok := selectedItem(m.inbox); ok && it.merge != nil {
			m.loading = true
			return m, tea.Batch(m.spinner.Tick, m.fetchMergeCmd(it.merge.title, m.merges.IDs(it.merge.title), it.merge.members))
		}
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchConversationCmd(e))

	case action == actSenderView:
		e := selectedEmail(m.inbox)
		if e == nil {
			return m, nil
		}
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchSenderCmd(e))

	case action == actMark: // mark/unmark current email for batch, advance cursor
		it, ok := selectedItem(m.inbox)
		if !ok {
			break
		}
		if it.merge != nil {
			all := true
			for _, mem := range it.merge.members {
				all = all && m.markedUIDs[mem.UID]
			}
			for _, mem := range it.merge.members {
				if all {
					delete(m.markedUIDs, mem.UID)
				} else {
					m.markedUIDs[mem.UID] = true
				}
			}
		} else if m.markedUIDs[it.email.UID] {
			delete(m.markedUIDs, it.email.UID)
		} else {
			m.markedUIDs[it.email.UID] = true
		}
		next := m.inbox.Index() + 1
		if next < len(m.inbox.Items()) {
			m.inbox.Select(next)
		}
		return m, m.applyFilter()

	}

	// Chord prefixes (g / space / M / D / , / z) — wait for the second key.
	// Checked after the action dispatch (prefix keys resolve to no action)
	// and before the list's own key handling, matching the old case order.
	if menu := m.keymapOr().ChordMenu(key); menu != "" {
		m.pendingKey = key
		m.status = menu
		return m, nil
	}

	// Forward remaining keys (j/k navigation, filter /) to list
	var cmd tea.Cmd
	m.inbox, cmd = m.inbox.Update(msg)
	if key == "j" || key == "down" {
		if more := m.loadMoreIfAtBottom(); more != nil {
			return m, tea.Batch(cmd, more)
		}
	}
	return m, cmd
}

// sortEmails sorts m.emails in place according to m.sortField / m.sortReverse,
// then refreshes the list widget.
func (m *Model) sortEmails() tea.Cmd {
	field, rev := m.sortField, m.sortReverse
	sort.SliceStable(m.emails, func(i, j int) bool {
		cmp := compareEmails(m.emails[i], m.emails[j], field)
		// Apply sort direction
		if rev {
			return cmp > 0 // descending: a > b means a comes first
		}
		return cmp < 0 // ascending: a < b means a comes first
	})
	return m.applyFilter()
}

// loadCmdHistory reads persisted command history from path (newest first).
// Returns nil on any error so startup is never blocked.
func loadCmdHistory(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// saveCmdHistory writes history to path (one entry per line, newest first).
// Called in a goroutine — errors are silently ignored.
func saveCmdHistory(path string, history []string) {
	content := strings.Join(history, "\n") + "\n"
	_ = os.WriteFile(path, []byte(content), 0o600)
}

// loadSpyPixelCache reads the spy pixel cache from disk.
// Lines prefixed with "+" have spy pixels, "-" were scanned clean.
func loadSpyPixelCache() (spyKeys, scannedKeys map[string]bool) {
	spyKeys = make(map[string]bool)
	scannedKeys = make(map[string]bool)
	data, err := os.ReadFile(config.SpyPixelCachePath())
	if err != nil {
		return
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if len(line) < 2 {
			continue
		}
		key := line[1:]
		switch line[0] {
		case '+':
			spyKeys[key] = true
			scannedKeys[key] = true
		case '-':
			scannedKeys[key] = true
		}
	}
	return
}

// saveSpyPixelCache writes a snapshot of the spy pixel cache to disk.
// Takes copied maps to avoid concurrent access.
func saveSpyPixelCache(spyKeys, scannedKeys map[string]bool) {
	var lines []string
	for k := range scannedKeys {
		if spyKeys[k] {
			lines = append(lines, "+"+k)
		} else {
			lines = append(lines, "-"+k)
		}
	}
	_ = os.WriteFile(config.SpyPixelCachePath(), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// safeGo runs fn in a goroutine with panic recovery. If the goroutine panics,
// the stack trace is logged to stderr and written to ~/.cache/neomd/crash.log.
func safeGo(fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				stack := debug.Stack()
				log.Printf("goroutine panic recovered: %v\n%s", r, stack)
				writeCrashLog(r, stack)
			}
		}()
		fn()
	}()
}

// writeCrashLog appends a panic record to the crash log file.
func writeCrashLog(r interface{}, stack []byte) {
	path := config.CrashLogPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "=== neomd crash at %s ===\npanic: %v\n%s\n\n", time.Now().Format(time.RFC3339), r, stack)
}

// copyMap returns a shallow copy of a map, safe for passing to goroutines.
func copyMap(m map[string]bool) map[string]bool {
	c := make(map[string]bool, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

func (m Model) shouldPrefixFolderInSubject() bool {
	if m.inMergeView() {
		return true
	}
	switch m.offTabFolder {
	case "Search", "Everything", "Thread", "Sender":
		return true
	default:
		return false
	}
}

// addCmdHistory prepends input to history (deduplicating) and caps at 5 entries.
func addCmdHistory(history []string, input string) []string {
	// Remove existing occurrence of the same command (dedup)
	out := history[:0:len(history)]
	for _, h := range history {
		if h != input {
			out = append(out, h)
		}
	}
	// Prepend newest entry
	result := make([]string, 1, len(out)+1)
	result[0] = input
	result = append(result, out...)
	if len(result) > 5 {
		result = result[:5]
	}
	return result
}

// applyFilter filters m.emails by filterText and showUnreadOnly and refreshes the list.
// Call this whenever filterText or showUnreadOnly changes.
func (m *Model) applyFilter() tea.Cmd {
	var filtered []imap.Email

	// Apply both text filter and unread filter
	for _, e := range m.emails {
		// Skip if unread-only mode is on and email is read
		if m.showUnreadOnly && e.Seen {
			continue
		}
		// Skip if a tag filter is on and the email carries none of its tags
		if !m.tags.tagFilterMatch(e) {
			continue
		}

		// Skip if text filter is active and doesn't match
		if m.filterText != "" {
			query := strings.ToLower(m.filterText)
			// In Sent folder, search To/CC/BCC instead of From — From is always us.
			// Known contact names are appended so searching a person's name
			// matches even when the header only carries the bare address.
			var hay string
			if len(m.folders) > 0 && m.activeFolder() == m.cfg.Folders.Sent {
				hay = strings.ToLower(e.To+" "+e.CC+" "+e.BCC+" "+e.Subject) + m.contactNamesFor(e.To, e.CC, e.BCC)
			} else {
				hay = strings.ToLower(e.From+" "+e.Subject) + m.contactNamesFor(e.From)
			}
			if !strings.Contains(hay, query) {
				continue
			}
		}

		filtered = append(filtered, e)
	}

	// If no filters are active, use all emails
	if m.filterText == "" && !m.showUnreadOnly && len(m.tags.active) == 0 {
		filtered = m.emails
	}

	noThread := len(m.folders) > 0 && m.activeFolder() == m.cfg.Folders.Sent
	var titleOf func(string) (string, bool)
	// Collapse merged rows in folder views and in the Search/Everything
	// off-tabs only. The T conversation, the V sender view and an opened
	// merge exist to show individual messages — collapsing there would hide
	// the very rows the user opened the view for.
	if m.merges != nil && (m.offTabFolder == "" || m.offTabFolder == "Search" || m.offTabFolder == "Everything") {
		titleOf = m.merges.TitleOf
	}
	if m.groupedView() {
		groups := groupEmails(filtered, m.cfg.MyAddressPatterns(), m.cfg.Screener.Groups.Order)
		cmd := setGroupedEmails(&m.inbox, groups, m.collapsedGroups, m.markedUIDs, m.spyPixelKeys, m.sortField, m.sortReverse, titleOf)
		// Row 0 is always a header: start (and stay after refreshes) on an
		// email row so the first I/O/F/P acts. za re-selects its header after.
		m.inbox.Select(nearestEmailRow(m.inbox.Items(), m.inbox.Index()))
		return cmd
	}
	return setEmails(&m.inbox, filtered, m.markedUIDs, m.spyPixelKeys, m.shouldPrefixFolderInSubject(), m.sortField, m.sortReverse, noThread, titleOf)
}

// toggleSelectedGroup folds or unfolds the ToScreen recipient group under the
// cursor (its header or any of its email rows) and leaves the cursor on that
// group's header.
func (m *Model) toggleSelectedGroup() tea.Cmd {
	if !m.groupedView() {
		m.status = "za: groups only in ToScreen ([screener.groups] enabled)"
		return nil
	}
	var key string
	switch it := m.inbox.SelectedItem().(type) {
	case groupHeaderItem:
		key = it.key
	case emailItem:
		key = it.group
	}
	if key == "" {
		return nil
	}
	if m.collapsedGroups == nil {
		m.collapsedGroups = make(map[string]bool)
	}
	if m.collapsedGroups[key] {
		delete(m.collapsedGroups, key)
	} else {
		m.collapsedGroups[key] = true
		// Folded mail is hidden: drop its marks so x/I/O elsewhere never
		// act on something the user can no longer see.
		mine := m.cfg.MyAddressPatterns()
		for _, e := range m.emails {
			if m.markedUIDs[e.UID] && recipientGroupKey(e, mine) == key {
				delete(m.markedUIDs, e.UID)
			}
		}
	}
	cmd := m.applyFilter()
	for i, it := range m.inbox.Items() {
		if h, ok := it.(groupHeaderItem); ok && h.key == key {
			m.inbox.Select(i)
			break
		}
	}
	return cmd
}

// groupedView reports whether the list shows ToScreen grouped by recipient:
// only the ToScreen folder tab itself, never off-tabs or IMAP search results.
func (m Model) groupedView() bool {
	return m.cfg != nil && m.cfg.Screener.Groups.IsEnabled() && len(m.folders) > 0 && m.offTabFolder == "" && !m.imapSearchResults &&
		m.activeFolder() == m.cfg.Folders.ToScreen
}

// handleChord dispatches two-key sequences (g<x>, M<x>, space<x>).
// handleChord dispatches two-key sequences (g<x>, M<x>, space<x>, D<x>,
// ,<x>, z<x>). The composed prefix+key resolves through the Keymap (the
// registry binds the combined forms: "gi", "Ma", ",m", "Di", "za", …);
// the space leader keeps its literal dispatch — its openers are not
// keymap actions yet.
func (m Model) handleChord(prefix, key string) (tea.Model, tea.Cmd) {
	if prefix == " " {
		if key == "/" {
			m.imapSearchActive = true
			m.imapSearchText = ""
			m.imapSearchResults = false
			return m, nil
		}
		if key == "w" {
			m.state = stateWelcome
			return m, nil
		}
		if key == "c" { // contacts picker
			m.prevState = m.state
			m.contactsFilter = ""
			m.contactsFilterActive = false
			m.contactsCursor = 0
			m.state = stateContacts
			return m, nil
		}
		if key == "S" {
			m.status = "Scanning for spy pixels…"
			return m, m.spyScanCmd()
		}
		// Tag picker: [tags] key (default "t"); on by default — inert while
		// [tags] enabled = false (openTags shows the hint).
		if m.cfg != nil && key == m.cfg.Tags.TagsKey() {
			return m.openTags()
		}
		if key == "n" { // private note on the cursor email
			return m.openNote()
		}
		if len(key) == 1 && key >= "1" && key <= "9" {
			idx := int(key[0] - '1') // 0-based
			if idx < len(m.folders) {
				if idx == m.activeFolderI {
					return m, nil
				}
				m.activeFolderI = idx
				m.leaveSyntheticView()
				return m, m.loadActiveFolder()
			}
		}
		if key != "esc" {
			m.status = fmt.Sprintf("leader: unknown key %q", key)
		}
		return m, nil

	}

	action, ok := m.keymapOr().Match(CtxInbox, prefix+key)
	if !ok {
		m.status = fmt.Sprintf("unknown: %s%s", prefix, key)
		return m, nil
	}

	switch action {
	case actGoTop:
		m.inbox.Select(0)
		return m, nil
	case actGotoSpam:
		return m.openVirtualFolder("Spam")
	case actGotoDrafts:
		return m.openVirtualFolder("Drafts")
	case actGotoEverything:
		m.loading = true
		return m, tea.Batch(m.spinner.Tick, m.fetchEverythingCmd())
	case actCollapseGroup:
		return m, m.toggleSelectedGroup()
	case actScreenApproveDomain, actScreenBlockDomain:
	if key != "i" && key != "o" {
		m.status = fmt.Sprintf("unknown: D%s  (use Di or Do)", key)
		return m, nil
	}
	e := selectedEmail(m.inbox)
	if e == nil {
		m.status = "No email selected for domain action."
		m.isError = true
		return m, nil
	}
	entry := domainEntry(e.From)
	if entry == "" {
		m.status = "Selected email has no parseable domain."
		m.isError = true
		return m, nil
	}
	action := strings.ToUpper(key)
	m.pendingDomainOp = &pendingDomainAction{entry: entry, action: action}
	verb := "IN"
	if action == "O" {
		verb = "OUT"
	}
	m.status = fmt.Sprintf("Screen %s domain %s? (y/n) — affects every future sender at this domain", verb, entry)
	return m, nil
	case actSortDateNewest, actSortDateOldest, actSortFromAsc, actSortFromDesc,
		actSortSizeAsc, actSortSizeDesc, actSortSubjectAsc, actSortSubjectDesc:
	specs := map[string]struct {
		field string
		rev   bool
	}{
		actSortDateNewest:  {"date", true},
		actSortDateOldest:  {"date", false},
		actSortFromAsc:     {"from", false},
		actSortFromDesc:    {"from", true},
		actSortSizeAsc:     {"size", false},
		actSortSizeDesc:    {"size", true},
		actSortSubjectAsc:  {"subject", false},
		actSortSubjectDesc: {"subject", true},
	}
	sp, ok := specs[action]
	if !ok {
		m.status = fmt.Sprintf("unknown: ,%s", key)
		return m, nil
	}
	m.sortField, m.sortReverse = sp.field, sp.rev
	labels := map[string]string{
		actSortDateNewest:  "date ↓ (newest first)",
		actSortDateOldest:  "date ↑ (oldest first)",
		actSortFromAsc:     "from A→Z",
		actSortFromDesc:    "from Z→A",
		actSortSizeAsc:     "size ↑ (smallest first)",
		actSortSizeDesc:    "size ↓ (largest first)",
		actSortSubjectAsc:  "subject A→Z",
		actSortSubjectDesc: "subject Z→A",
	}
	m.status = "Sort: " + labels[action]
	return m, m.sortEmails()
	case actGotoInbox, actGotoFeed, actGotoPapertrail, actGotoTrash, actGotoSent,
		actGotoToscreen, actGotoArchive, actGotoWaiting, actGotoWork,
		actGotoScheduled, actGotoSomeday, actGotoScreenedout:
	folderByAction := map[string]string{
		actGotoInbox:       "Inbox",
		actGotoFeed:        "Feed",
		actGotoPapertrail:  "PaperTrail",
		actGotoTrash:       "Trash",
		actGotoSent:        "Sent",
		actGotoToscreen:    "ToScreen",
		actGotoArchive:     "Archive",
		actGotoWaiting:     "Waiting",
		actGotoWork:        "Work",
		actGotoScheduled:   "Scheduled",
		actGotoSomeday:     "Someday",
		actGotoScreenedout: "ScreenedOut",
	}
	name, ok := folderByAction[action]
	if !ok {
		m.status = fmt.Sprintf("unknown: g%s", key)
		return m, nil
	}
	for i, f := range m.folders {
		if f == name {
			if i == m.activeFolderI && m.offTabFolder == "" {
				return m, nil
			}
			m.activeFolderI = i
			m.leaveSyntheticView()
			return m, m.loadActiveFolder()
		}
	}
	m.status = fmt.Sprintf("unknown: g%s", key)
	return m, nil
	case actMoveInbox, actMoveArchive, actMoveFeed, actMovePapertrail,
		actMoveTrash, actMoveSent, actMoveScreenedout, actMoveWaiting,
		actMoveScheduled, actMoveSomeday, actMoveToscreen, actMoveWorkMove:
		targets := m.targetEmails()
		if len(targets) == 0 {
			return m, nil
		}
	dstByAction := map[string]string{
		actMoveInbox:       m.cfg.Folders.Inbox,
		actMoveArchive:     m.cfg.Folders.Archive,
		actMoveFeed:        m.cfg.Folders.Feed,
		actMovePapertrail:  m.cfg.Folders.PaperTrail,
		actMoveTrash:       m.cfg.Folders.Trash,
		actMoveSent:        m.cfg.Folders.Sent,
		actMoveScreenedout: m.cfg.Folders.ScreenedOut,
		actMoveWaiting:     m.cfg.Folders.Waiting,
		actMoveScheduled:   m.cfg.Folders.Scheduled,
		actMoveSomeday:     m.cfg.Folders.Someday,
		actMoveToscreen:    m.cfg.Folders.ToScreen,
	}
	if m.cfg.Folders.Work != "" {
		dstByAction[actMoveWorkMove] = m.cfg.Folders.Work
	}
	dst, ok := dstByAction[action]
	if !ok {
		m.status = fmt.Sprintf("unknown: M%s", key)
		return m, nil
	}
	m.bulkProgress = m.newBulkOp("Moving", len(targets))
	m.status, m.isError = "Moving…", false
	return m, tea.Batch(m.optimisticRemove(targets, m.batchMoveCmd(targets, dst)), m.spinner.Tick)
	}
	return m, nil
}

func (m Model) updateReader(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Handle reader chords
	if m.readerPending != "" {
		pending := m.readerPending
		m.readerPending = ""
		switch pending {
		case " ": // space + digit opens link (1-10)
			if len(key) == 1 && key >= "0" && key <= "9" {
				var idx int
				if key == "0" {
					idx = 9
				} else {
					idx = int(key[0] - '1')
				}
				if idx < len(m.openLinks) {
					return m, m.openLinkCmd(m.openLinks[idx].URL)
				}
				m.status = fmt.Sprintf("No link [%s].", key)
				return m, nil
			}
			// space + l = prefix for links 11-99 (two digits)
			if key == "l" {
				m.readerPending = "l"
				m.status = "link number (11-99): l__"
				return m, nil
			}
			// space + d = download raw EML source
			if key == "d" {
				m.status = "Downloading EML…"
				m.isError = false
				return m, m.downloadEMLCmd()
			}
			// space + h = toggle raw header block (mutt-style)
			if key == "h" {
				if m.openRawHeaders != "" {
					return m.toggleHeadersView(), nil
				}
				m.status = "Fetching headers…"
				m.isError = false
				return m, m.fetchRawHeadersCmd("show")
			}
			// space + u = unsubscribe via List-Unsubscribe header or footer link
			if key == "u" {
				if m.openRawHeaders != "" {
					return m.unsubscribe()
				}
				m.status = "Looking for unsubscribe link…"
				m.isError = false
				return m, m.fetchRawHeadersCmd("unsubscribe")
			}
			// space + v = leader for calendar RSVP chord (v + a/d/t/o)
			if key == "v" {
				if m.calendarInvite() == nil {
					m.status = "No calendar invite in this email."
					return m, nil
				}
				m.readerPending = "v"
				m.status = "rsvp: a=accept · d=decline · t=tentative · o=open in calendar app"
				return m, nil
			}
			// space + n = private note on the open email (popup; e edits)
			if key == "n" {
				return m.openNote()
			}
			// space + b / B = add open email's sender (or @domain) to notify.txt
			// ("bell"; n is taken by notes)
			if key == "b" || key == "B" {
				if m.openEmail == nil {
					return m, nil
				}
				entry := strings.ToLower(extractEmailAddr(m.openEmail.From))
				if key == "B" {
					entry = domainEntry(m.openEmail.From)
				}
				if entry == "" {
					m.status = "Could not parse sender address."
					m.isError = true
					return m, nil
				}
				if err := m.screener.AddNotify(entry); err != nil {
					m.status = "Add to notify.txt failed: " + err.Error()
					m.isError = true
					return m, nil
				}
				m.status = fmt.Sprintf("Added %s to notify.txt — desktop notifications will fire for new mail from this %s.",
					entry, map[bool]string{true: "domain", false: "sender"}[key == "B"])
				return m, nil
			}
			// Not a digit or 'l' — fall through
		case "l": // l + first digit (waiting for second digit)
			if len(key) == 1 && key >= "0" && key <= "9" {
				m.readerPending = "l" + key
				m.status = fmt.Sprintf("link number: l%s_", key)
				return m, nil
			}
			// Not a digit — fall through
		case "g": // gg = top of email
			if key == "g" {
				m.reader.GotoTop()
				return m, nil
			}
		case "v": // <space> v {a|d|t|o} — calendar RSVP chord
			// An invite the lazy body fetch left on the server is downloaded
			// first; the chord continues from attachmentFetchedMsg.
			if strings.Contains("adto", key) && key != "" {
				for i, a := range m.openAttachments {
					if a.IsCalendarInvite && attachmentOnServer(a) {
						then := "rsvp:" + key
						if key == "o" {
							then = "ics"
						}
						m.status = downloadingStatus(a)
						m.isError = false
						return m, m.fetchAttachmentCmd(i, then)
					}
				}
			}
			switch key {
			case "a":
				return m, m.sendRSVPCmd(calendar.StatusAccepted)
			case "d":
				return m, m.sendRSVPCmd(calendar.StatusDeclined)
			case "t":
				return m, m.sendRSVPCmd(calendar.StatusTentative)
			case "o":
				return m, m.openICSCmd()
			default:
				m.status = fmt.Sprintf("rsvp: unknown chord v%s — use a/d/t/o or esc", key)
				m.isError = true
				return m, nil
			}
		case "D": // Di / Do = domain-level screen IN / OUT for the open email
			if key != "i" && key != "o" {
				m.status = fmt.Sprintf("unknown: D%s  (use Di or Do)", key)
				m.isError = true
				return m, nil
			}
			if m.openEmail == nil {
				return m, nil
			}
			entry := domainEntry(m.openEmail.From)
			if entry == "" {
				m.status = "Open email has no parseable domain."
				m.isError = true
				return m, nil
			}
			action := strings.ToUpper(key)
			m.pendingDomainOp = &pendingDomainAction{entry: entry, action: action}
			verb := "IN"
			if action == "O" {
				verb = "OUT"
			}
			m.status = fmt.Sprintf("Screen %s domain %s? (y/n) — affects every future sender at this domain", verb, entry)
			return m, nil
		default:
			// Handle "l[0-9]" pattern (first digit entered, waiting for second)
			if len(pending) == 2 && pending[0] == 'l' && pending[1] >= '0' && pending[1] <= '9' {
				if len(key) == 1 && key >= "0" && key <= "9" {
					// Parse two-digit number
					numStr := string(pending[1]) + key
					num, _ := strconv.Atoi(numStr)
					idx := num - 1 // convert to 0-based index
					if idx >= 0 && idx < len(m.openLinks) {
						return m, m.openLinkCmd(m.openLinks[idx].URL)
					}
					m.status = fmt.Sprintf("No link [%d].", num)
					return m, nil
				}
			}
		}
	}

	// Pending domain-screen confirmation (set by Di / Do chord) — only y/n accepted.
	if m.pendingDomainOp != nil {
		switch key {
		case "y":
			op := m.pendingDomainOp
			m.pendingDomainOp = nil
			return m.execDomainScreen(op)
		case "n", "esc":
			m.pendingDomainOp = nil
			m.status = "Cancelled."
			return m, nil
		default:
			// Any other key cancels the confirmation but does not consume the key.
			m.pendingDomainOp = nil
			m.status = ""
		}
	}

	// Keymap dispatch (reader context): same resolution rules as the
	// inbox — unbound keys (viewport scrolls) fall through to the
	// bubbles viewport below.
	action, _ := m.keymapOr().Match(CtxReader, key)
	switch {
	case action == actGoBack:
		m.state = stateInbox
		m.readerPending = ""
		// Clear mark-as-read timer state when exiting reader
		m.markAsReadUID = 0
		m.markAsReadFolder = ""
		// Rebuild inbox list so ⊙ spy pixel indicator appears immediately
		if m.openSpyPixels.Count > 0 {
			return m, m.applyFilter()
		}
		return m, nil
	case action == actOpenEditor:
		return m.openInNeovim()
	case action == actContinueDraft:
		return m.continueDraft()
	case action == actOpenW3m:
		return m.openInW3m()
	case action == actOpenBrowser:
		return m.openInBrowser()
	case action == actOpenWebVersion:
		return m.openWebVersion()
	case action == actReply:
		if m.openEmail != nil {
			return m.launchReplyCmd()
		}
	case action == actReload:
		m.imapCli().ResetMailboxSelection() // force fresh SELECT to see new messages
		m.loading = true
		m.refreshing = false
		return m, tea.Batch(m.spinner.Tick, m.fetchFolderCmd(m.activeFolder()))
	case action == actReplyAll:
		if m.openEmail != nil {
			return m.launchReplyAllCmd()
		}
	case action == actReact:
		if m.openEmail != nil {
			return m.enterReactionMode(m.openEmail)
		}
	case action == actForward:
		if m.openEmail != nil {
			return m.launchForwardCmd()
		}
	case action == actThread:
		if m.openEmail != nil {
			m.loading = true
			m.state = stateInbox
			// Clear mark-as-read timer state when switching to conversation view
			m.markAsReadUID = 0
			m.markAsReadFolder = ""
			return m, tea.Batch(m.spinner.Tick, m.fetchConversationCmd(m.openEmail))
		}
	case action == actAttachmentOpen:
		idx := int(msg.String()[0] - '1') // 0-based
		if idx < len(m.openAttachments) {
			if a := m.openAttachments[idx]; attachmentOnServer(a) {
				m.status = downloadingStatus(a)
				m.isError = false
				return m, m.fetchAttachmentCmd(idx, "open")
			}
			return m, m.downloadOpenAttachmentCmd(m.openAttachments[idx])
		}
	case key == " ":
		m.readerPending = " "
		var hints []string
		if len(m.openLinks) > 10 {
			hints = append(hints, "1-0 links", "l11-99 links 11+")
		} else if len(m.openLinks) > 0 {
			hints = append(hints, "1-0 links")
		}
		hints = append(hints, "h headers", "u unsubscribe", "d download .eml", "n note", "b add sender to notify.txt", "B add @domain to notify.txt")
		m.status = "space: " + strings.Join(hints, "  ·  ")
		return m, nil
	case key == "g":
		m.readerPending = "g"
		return m, nil
	case key == "G":
		m.reader.GotoBottom()
		return m, nil
	case key == "D":
		m.readerPending = "D"
		m.status = "domain screen:  Di in (@domain → screened_in)  Do out (@domain → screened_out)  (esc to cancel)"
		return m, nil
	}
	var cmd tea.Cmd
	m.reader, cmd = m.reader.Update(msg)
	return m, cmd
}

// openLinkCmd opens a URL in $BROWSER (or xdg-open).
// Only http://, https://, and mailto: schemes are allowed to prevent
// javascript:, data:, or other potentially dangerous URL schemes.
func (m Model) openLinkCmd(url string) tea.Cmd {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "mailto:") {
		return func() tea.Msg {
			return errMsg{fmt.Errorf("blocked unsafe URL scheme: %s", url)}
		}
	}
	browser := os.Getenv("BROWSER")
	if browser == "" {
		browser = "xdg-open"
	}
	return func() tea.Msg {
		cmd := exec.Command(browser, url)
		_ = cmd.Start()
		return nil
	}
}

// openInBrowser writes the email as HTML to a temp file and opens it in
// $BROWSER (xdg-open as fallback). Uses cmd.Start() — not ExecProcess — because
// GUI browsers (and xdg-open) exit immediately after handing off; ExecProcess
// would delete the temp file before the browser has loaded it.
func (m Model) openInBrowser() (tea.Model, tea.Cmd) {
	if m.openBody == "" {
		return m, nil
	}

	var htmlBody string
	if m.openHTMLBody != "" {
		htmlBody = render.SanitizeForBrowser(m.openHTMLBody)
	} else {
		var err error
		htmlBody, err = render.ToHTML(m.openBody)
		if err != nil {
			htmlBody = "<pre>" + m.openBody + "</pre>"
		}
	}

	// Save inline image attachments (Content-ID) to temp files and rewrite
	// cid: references to file:// URLs so the browser can display them.
	var tmpImages []string
	for _, a := range m.openAttachments {
		if a.ContentID == "" || len(a.Data) == 0 {
			continue
		}
		// Sanitize ContentID and Filename to prevent path traversal attacks
		safeCID := strings.ReplaceAll(a.ContentID, string(os.PathSeparator), "_")
		safeCID = strings.ReplaceAll(safeCID, "..", "_")
		safeName := filepath.Base(a.Filename)

		imgPath := filepath.Join(neomdTempDir(), "cid-"+safeCID+"-"+safeName)

		// Verify the path is still under neomdTempDir()
		if !strings.HasPrefix(imgPath, neomdTempDir()) {
			continue
		}

		if err := os.WriteFile(imgPath, a.Data, 0o600); err != nil {
			continue
		}
		tmpImages = append(tmpImages, imgPath)
		// Replace cid:XYZ with file:///path (case-sensitive match)
		htmlBody = strings.ReplaceAll(htmlBody, "cid:"+a.ContentID, "file://"+imgPath)
	}

	f, err := os.CreateTemp(neomdTempDir(), "neomd-view-*.html")
	if err != nil {
		m.status = "open: " + err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(htmlBody) //nolint
	f.Close()

	browser := os.Getenv("BROWSER")
	if browser == "" {
		browser = "xdg-open"
	}

	return m, func() tea.Msg {
		cmd := exec.Command(browser, tmpPath)
		_ = cmd.Start()
		// xdg-open exits immediately after handing off to the browser process,
		// so cmd.Wait() returns before the browser has read the file.
		// Sleep long enough for any browser to finish loading from disk.
		safeGo(func() {
			time.Sleep(15 * time.Second)
			os.Remove(tmpPath)
			for _, p := range tmpImages {
				os.Remove(p)
			}
		})
		return nil
	}
}

// openInW3m writes the email as HTML to a temp file and opens it in w3m.
// w3m is a TUI process so ExecProcess (suspend/resume) is correct here.
func (m Model) openInW3m() (tea.Model, tea.Cmd) {
	if m.openBody == "" {
		return m, nil
	}

	var htmlBody string
	if m.openHTMLBody != "" {
		htmlBody = render.SanitizeForBrowser(m.openHTMLBody)
	} else {
		var err error
		htmlBody, err = render.ToHTML(m.openBody)
		if err != nil {
			htmlBody = "<pre>" + m.openBody + "</pre>"
		}
	}

	f, err := os.CreateTemp(neomdTempDir(), "neomd-view-*.html")
	if err != nil {
		m.status = "open: " + err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(htmlBody) //nolint
	f.Close()

	cmd := exec.Command("w3m", tmpPath)
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg {
		os.Remove(tmpPath)
		if err != nil {
			return errMsg{err}
		}
		return nil
	})
}

// openWebVersion opens the canonical "view online" URL for this email in $BROWSER.
// URL is extracted at fetch time from the List-Post header or plain-text preamble
// (Substack: "View this post on the web at …"). Falls back to HTML anchor scan.
func (m Model) openWebVersion() (tea.Model, tea.Cmd) {
	url := m.openWebURL
	if url == "" {
		url = extractWebVersionURL(m.openHTMLBody) // HTML anchor scan as last resort
	}
	if url == "" {
		m.status = "No web version link found in this email."
		return m, nil
	}
	lower := strings.ToLower(url)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		m.status = "Blocked: URL has unsafe scheme."
		return m, nil
	}

	browser := os.Getenv("BROWSER")
	if browser == "" {
		browser = "xdg-open"
	}
	return m, func() tea.Msg {
		_ = exec.Command(browser, url).Start()
		return nil
	}
}

// expectedMimePrefix maps common file extensions to expected MIME type prefixes.
// If magic-byte detection returns something outside the expected prefix, the file is suspicious.
var expectedMimePrefix = map[string]string{
	".png": "image/", ".jpg": "image/", ".jpeg": "image/", ".gif": "image/",
	".webp": "image/", ".bmp": "image/", ".ico": "image/",
	".pdf": "application/pdf",
	".zip": "application/zip", ".gz": "application/",
	".doc": "application/", ".docx": "application/", ".xls": "application/", ".xlsx": "application/",
	".mp3": "audio/", ".wav": "audio/", ".ogg": "audio/",
	".mp4": "video/", ".webm": "video/", ".avi": "video/",
}

// isMimeMismatch returns true if the file extension claims to be a safe type
// but magic-byte detection says otherwise (e.g. a script disguised as .png).
func isMimeMismatch(ext, detected string) bool {
	// SVG is XML-based, so DetectContentType returns text/xml, text/plain, or
	// text/html — all valid for real SVGs. Only flag binary content as suspicious.
	if ext == ".svg" {
		return !strings.HasPrefix(detected, "text/") && !strings.HasPrefix(detected, "image/")
	}
	expected, ok := expectedMimePrefix[ext]
	if !ok {
		return false // unknown extension — can't validate, let it through
	}
	return !strings.HasPrefix(detected, expected)
}

// dangerousExts lists file extensions that should not be auto-opened with xdg-open
// because they could execute arbitrary code.
var dangerousExts = map[string]bool{
	".sh": true, ".bash": true, ".zsh": true, ".fish": true,
	".exe": true, ".bat": true, ".cmd": true, ".com": true, ".scr": true, ".msi": true,
	".desktop": true, ".app": true, ".command": true, ".action": true,
	".py": true, ".rb": true, ".pl": true, ".ps1": true,
	".jar": true, ".class": true,
}

// downloadOpenAttachmentCmd saves the attachment to ~/Downloads and opens it
// with xdg-open (non-blocking — does not suspend the TUI).
// Dangerous file types are saved but NOT auto-opened.
func (m Model) downloadOpenAttachmentCmd(a imap.Attachment) tea.Cmd {
	return func() tea.Msg {
		home, err := os.UserHomeDir()
		if err != nil {
			return attachOpenDoneMsg{err: err}
		}
		dir := filepath.Join(home, "Downloads")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return attachOpenDoneMsg{err: fmt.Errorf("create Downloads: %w", err)}
		}
		// Avoid overwriting existing files by appending a counter before the extension.
		// Reject filenames that would escape the Downloads dir when joined.
		// filepath.Base("..") returns "..", filepath.Base("") returns ".".
		base := filepath.Base(a.Filename)
		if base == "" || base == "." || base == ".." || base == "/" || strings.ContainsRune(base, os.PathSeparator) {
			base = fmt.Sprintf("attachment-%d", time.Now().Unix())
		}
		dst := filepath.Join(dir, base)
		if _, err := os.Stat(dst); err == nil {
			ext := filepath.Ext(base)
			name := base[:len(base)-len(ext)]
			for i := 1; ; i++ {
				dst = filepath.Join(dir, fmt.Sprintf("%s_%d%s", name, i, ext))
				if _, err := os.Stat(dst); os.IsNotExist(err) {
					break
				}
			}
		}
		if err := os.WriteFile(dst, a.Data, 0o644); err != nil {
			return attachOpenDoneMsg{err: fmt.Errorf("save attachment: %w", err)}
		}
		ext := strings.ToLower(filepath.Ext(base))
		if dangerousExts[ext] {
			return attachOpenDoneMsg{path: dst, dangerous: true, reason: fmt.Sprintf("executable extension %s", ext)}
		}
		// Magic-byte check: detect actual content type from file bytes.
		// Flags mismatches like a .sh disguised as .png (detected as text/plain, not image/png).
		if detected := http.DetectContentType(a.Data); isMimeMismatch(ext, detected) {
			// Extract just the MIME type without params for the message
			mimeType := detected
			if i := strings.IndexByte(mimeType, ';'); i >= 0 {
				mimeType = strings.TrimSpace(mimeType[:i])
			}
			return attachOpenDoneMsg{path: dst, dangerous: true, reason: fmt.Sprintf("content is %s, not %s", mimeType, ext)}
		}
		_ = exec.Command("xdg-open", dst).Start()
		return attachOpenDoneMsg{path: dst}
	}
}

// fetchRawHeadersCmd fetches the raw MIME source (same FETCH as the .eml
// download) and returns only its header block; action is passed through to
// rawHeadersMsg so the handler knows whether to show or unsubscribe.
func (m Model) fetchRawHeadersCmd(action string) tea.Cmd {
	e := m.openEmail
	if e == nil {
		return nil
	}
	cli := m.imapCli()
	folder := e.Folder
	uid := e.UID
	return func() tea.Msg {
		raw, err := cli.FetchRaw(nil, folder, uid)
		if err != nil {
			return rawHeadersMsg{err: err, action: action}
		}
		return rawHeadersMsg{headers: headerBlock(raw), action: action}
	}
}

// toggleHeadersView cycles the reader viewport: rendered body → curated
// headers (mutt's weed list) → full raw header block → body again. Requires
// openRawHeaders to be populated.
func (m Model) toggleHeadersView() Model {
	m.headersMode = (m.headersMode + 1) % 3
	m.isError = false
	switch m.headersMode {
	case 1:
		m.reader.SetContent(lipgloss.NewStyle().Width(m.width).Render(weedHeaders(m.openRawHeaders)))
		m.status = "key headers  ·  <space>h for all headers"
	case 2:
		m.reader.SetContent(lipgloss.NewStyle().Width(m.width).Render(m.openRawHeaders))
		m.status = "all headers  ·  <space>h to return to the email"
	default:
		_ = loadEmailIntoReader(&m.reader, m.openEmail, m.openBody, m.openAttachments, m.openSpyPixels, m.openLinks, glamourStyleFor(m.cfg.UI.Theme), m.width)
		m.status = ""
	}
	m.reader.GotoTop()
	return m
}

// unsubscribe resolves the open email's unsubscribe target, first hit wins:
// List-Unsubscribe https entry → $BROWSER; List-Unsubscribe mailto entry →
// prefilled compose; otherwise the first body link mentioning "unsubscribe".
// Requires openRawHeaders to be populated.
func (m Model) unsubscribe() (tea.Model, tea.Cmd) {
	https, mailto := parseListUnsubscribe(headerValue(m.openRawHeaders, "List-Unsubscribe"))
	if https != "" {
		m.status = "unsubscribe: opened " + https
		m.isError = false
		return m, m.openLinkCmd(https)
	}
	if mailto != "" {
		to, subject := parseMailto(mailto)
		if to != "" {
			// Same prefill as the contacts picker / mailto compose.
			m.attachments = nil
			m.compose.reset()
			m.presendFromI = m.defaultFromIndex()
			m.compose.to.SetValue(to)
			m.compose.subject.SetValue(subject)
			m.compose.showStartIfLong()
			m.state = stateCompose
			m.status = "unsubscribe: compose to " + to
			m.isError = false
			return m, nil
		}
	}
	if u := findUnsubscribeLink(m.openLinks); u != "" {
		m.status = "unsubscribe: opened footer link " + u
		m.isError = false
		return m, m.openLinkCmd(u)
	}
	m.status = "No unsubscribe link found (no List-Unsubscribe header, no matching body link)."
	m.isError = true
	return m, nil
}

// downloadEMLCmd fetches the raw MIME source and saves it as .eml to ~/Downloads.
func (m Model) downloadEMLCmd() tea.Cmd {
	e := m.openEmail
	if e == nil {
		return nil
	}
	cli := m.imapCli()
	folder := e.Folder
	uid := e.UID
	subject := e.Subject
	emailDate := e.Date
	return func() tea.Msg {
		raw, err := cli.FetchRaw(nil, folder, uid)
		if err != nil {
			return emlDownloadedMsg{err: err}
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return emlDownloadedMsg{err: err}
		}
		dir := filepath.Join(home, "Downloads")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return emlDownloadedMsg{err: fmt.Errorf("create Downloads: %w", err)}
		}
		// Sanitize subject for filename
		safe := strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
				return '_'
			}
			return r
		}, subject)
		if len(safe) > 80 {
			safe = safe[:80]
		}
		if safe == "" {
			safe = "email"
		}
		datePart := emailDate.Format("20060102")
		base := fmt.Sprintf("neomd-%s-%s.eml", datePart, safe)
		dst := filepath.Join(dir, base)
		if _, err := os.Stat(dst); err == nil {
			for i := 1; ; i++ {
				dst = filepath.Join(dir, fmt.Sprintf("neomd-%s-%s_%d.eml", datePart, safe, i))
				if _, err := os.Stat(dst); os.IsNotExist(err) {
					break
				}
			}
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			return emlDownloadedMsg{err: fmt.Errorf("save EML: %w", err)}
		}
		return emlDownloadedMsg{path: dst}
	}
}

// rsvpDoneMsg is fired when an RSVP send completes.
type rsvpDoneMsg struct {
	status calendar.Status
	err    error
}

// icsOpenedMsg is fired after writing the .ics to ~/.cache and invoking
// the configured calendar open_command.
type icsOpenedMsg struct {
	path string
	err  error
}

// calendarInvite returns the first calendar invite attachment on the
// currently open email, or nil if none.
func (m Model) calendarInvite() *imap.Attachment {
	for i := range m.openAttachments {
		if m.openAttachments[i].IsCalendarInvite {
			return &m.openAttachments[i]
		}
	}
	return nil
}

// sendRSVPCmd builds an iMIP REPLY message and sends it to the event
// organizer. The responder address is the active account's user email.
func (m Model) sendRSVPCmd(status calendar.Status) tea.Cmd {
	att := m.calendarInvite()
	if att == nil {
		m.status = "No calendar invite to RSVP to."
		return nil
	}
	ev, err := calendar.Parse(att.Data)
	if err != nil {
		m.status = "RSVP parse: " + err.Error()
		m.isError = true
		return nil
	}
	if ev.Organizer == "" {
		m.status = "RSVP: invite has no ORGANIZER — cannot determine recipient."
		m.isError = true
		return nil
	}

	acct := m.activeAccount()
	responder := acct.User
	from := acct.From
	if from == "" {
		from = responder
	}

	reply, err := calendar.BuildRSVP(att.Data, responder, status)
	if err != nil {
		m.status = "RSVP build: " + err.Error()
		m.isError = true
		return nil
	}

	// Subject prefix matches what Gmail's own native "Yes / Maybe / No"
	// buttons emit: "Accepted: <event>", "Declined: <event>",
	// "Tentative: <event>". Gmail's iMIP processor uses this prefix as one
	// of its signals to match the REPLY to a calendar event; "Re: <event>"
	// gets treated as an ordinary reply and the calendar isn't updated.
	low := strings.ToLower(string(status))
	verb := strings.ToUpper(low[:1]) + low[1:]
	subject := verb + ": " + ev.Summary
	plain := fmt.Sprintf("%s: %s\n", verb, ev.Summary)
	if when := ev.FormatTime(); when != "" {
		plain += when
		if ev.Location != "" {
			plain += " at " + ev.Location
		}
		plain += "\n"
	}

	var inReplyTo, references string
	if m.openEmail != nil {
		inReplyTo = m.openEmail.MessageID
		references = m.openEmail.References
	}

	raw, err := smtp.BuildRSVPMessage(from, ev.Organizer, subject, plain, reply, inReplyTo, references)
	if err != nil {
		m.status = "RSVP MIME: " + err.Error()
		m.isError = true
		return nil
	}

	h, p := splitAddr(acct.SMTP)
	cfg := smtp.Config{
		Host: h, Port: p,
		User:        acct.User,
		Password:    acct.Password,
		From:        from,
		STARTTLS:    acct.STARTTLS,
		TLSCertFile: acct.TLSCertFile,
		TokenSource: m.tokenSourceFor(acct.Name),
	}

	to := ev.Organizer
	sentCli := m.sentDraftsIMAPClient()
	sentFolder := m.cfg.Folders.Sent
	openEmail := m.openEmail
	replyCli := m.imapCliForAccount(acct.Name)
	return func() tea.Msg {
		if err := smtp.SendRaw(cfg, []string{to}, raw); err != nil {
			return rsvpDoneMsg{status: status, err: err}
		}
		// Save a copy to Sent so the user has an audit trail of which
		// RSVPs they sent — regular replies save, RSVPs should too.
		// Non-fatal: if SaveSent fails the RSVP is already on the wire.
		if sentCli != nil && sentFolder != "" {
			_ = sentCli.SaveSent(nil, sentFolder, raw)
		}
		// Mark the original invite as \Answered so the inbox shows the
		// reply indicator (·), matching reply / forward behaviour.
		if openEmail != nil && replyCli != nil {
			_ = replyCli.MarkAnswered(nil, openEmail.Folder, openEmail.UID)
		}
		return rsvpDoneMsg{status: status}
	}
}

// openICSCmd writes the calendar invite to ~/.cache/neomd/ical/ and runs
// the configured open_command (default xdg-open). Lets the user import
// the event into their local calendar app (e.g. morgen, khal, GNOME).
func (m Model) openICSCmd() tea.Cmd {
	att := m.calendarInvite()
	if att == nil {
		m.status = "No calendar invite to open."
		return nil
	}
	// Split open_command on whitespace so configs like
	// `open_command = "khal import"` exec the binary `khal` with arg
	// `import`, not a literal binary named "khal import". Empty falls back
	// to xdg-open. Quoted multi-word paths are not supported here — users
	// who need that should symlink or wrap in a shell script.
	cmdParts := strings.Fields(strings.TrimSpace(m.cfg.Calendar.OpenCommand))
	if len(cmdParts) == 0 {
		cmdParts = []string{"xdg-open"}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		m.status = "open .ics: " + err.Error()
		m.isError = true
		return nil
	}
	dir := filepath.Join(home, ".cache", "neomd", "ical")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		m.status = "open .ics: " + err.Error()
		m.isError = true
		return nil
	}
	// Path traversal hardening: filepath.Base() strips any directory
	// components the sender may have stuck in Content-Disposition: filename
	// (e.g. "../../../.bashrc" → ".bashrc"). Note that filepath.Base("..")
	// returns ".." and filepath.Base("") returns "." — both would escape the
	// cache dir when joined, so reject them and fall back to a safe default.
	name := filepath.Base(att.Filename)
	if name == "" || name == "." || name == ".." || name == "/" || strings.ContainsRune(name, os.PathSeparator) {
		name = fmt.Sprintf("invite-%d.ics", time.Now().Unix())
	}
	dst := filepath.Join(dir, name)
	if err := os.WriteFile(dst, att.Data, 0o600); err != nil {
		m.status = "open .ics: " + err.Error()
		m.isError = true
		return nil
	}

	return func() tea.Msg {
		args := append(cmdParts[1:], dst)
		if err := exec.Command(cmdParts[0], args...).Start(); err != nil {
			return icsOpenedMsg{path: dst, err: err}
		}
		return icsOpenedMsg{path: dst}
	}
}

// extractWebVersionURL looks for the "view in browser" / "read online" link
// that newsletter platforms insert near the top of every HTML email.
// Searches only the first 3000 bytes (the link is always in the preheader).
func extractWebVersionURL(body string) string {
	// Limit search to the top of the email where "view online" links live.
	top := body
	if len(top) > 3000 {
		top = top[:3000]
	}

	// Anchor text patterns used by major platforms:
	//   "View in browser"      — Mailchimp, generic
	//   "View online"          — many platforms
	//   "Read online"          — ConvertKit, generic
	//   "Read on Substack"     — Substack
	//   "Read on Beehiiv"      — Beehiiv
	//   "Open in browser"      — Ghost
	//   "View web version"     — generic
	//   "View this email"      — Mailchimp variant
	re := regexp.MustCompile(`(?i)<a[^>]+href=["']([^"'#][^"']*?)["'][^>]*>\s*(?:[^<]*\s)?(?:view|read|open|see)\b[^<]*</a>`)
	for _, m := range re.FindAllStringSubmatch(top, -1) {
		u := m[1]
		if strings.HasPrefix(u, "http") {
			return u
		}
	}
	return ""
}

// neovimViewHeader formats the metadata block shown at the top of `nvim -R`
// when opening an email read-only (`e` in the reader), matching renderEmailHeader
// by including Cc and Bcc whenever present.
func neovimViewHeader(e *imap.Email) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString(fmt.Sprintf("From:    %s\n", e.From))
	b.WriteString(fmt.Sprintf("To:      %s\n", e.To))
	if e.CC != "" {
		b.WriteString(fmt.Sprintf("Cc:      %s\n", e.CC))
	}
	if e.BCC != "" {
		b.WriteString(fmt.Sprintf("Bcc:     %s\n", e.BCC))
	}
	b.WriteString(fmt.Sprintf("Subject: %s\n", e.Subject))
	b.WriteString(fmt.Sprintf("Date:    %s\n", e.Date.Format("Mon, 02 Jan 2006 15:04:05 -0700")))
	b.WriteString("---\n\n")
	return b.String()
}

// openInNeovim opens the current email's markdown body in nvim -R (read-only)
// so the user can search, copy, and navigate with full vim motions.
func (m Model) openInNeovim() (tea.Model, tea.Cmd) {
	if m.openEmail == nil || m.openBody == "" {
		return m, nil
	}

	// Build a header block so the file is self-contained in neovim.
	header := neovimViewHeader(m.openEmail)

	cmd, tmpPath, err := editor.View(header + m.openBody)
	if err != nil {
		m.status = "nvim: " + err.Error()
		m.isError = true
		return m, nil
	}
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg {
		os.Remove(tmpPath)
		if err != nil {
			return errMsg{err}
		}
		return nil
	})
}

// cleanupRequeuedCmd moves the superseded queued send-later message to Trash
// (recoverable — never expunged) once its replacement is safely stored or sent.
func (m Model) cleanupRequeuedCmd(r requeueRef) tea.Cmd {
	cli := m.imapCliForAccount(r.account)
	trash := m.cfg.Folders.Trash
	return func() tea.Msg {
		if cli == nil {
			return requeueCleanupDoneMsg{folder: r.folder, err: fmt.Errorf("no IMAP client for account %q", r.account)}
		}
		_, err := cli.MoveMessage(nil, r.folder, r.uid, trash)
		return requeueCleanupDoneMsg{folder: r.folder, err: err}
	}
}

// continueDraft opens the current email as an editable compose session,
// pre-filling To/CC/Subject and body from the saved draft. Saving in the
// editor goes through the normal pre-send review (enter to send, d to re-save).
// Continuing a QUEUED send-later message (X-Neomd-Send-At present) remembers
// the original so a successful re-schedule or send replaces it instead of
// leaving two copies for the daemon to deliver.
func (m Model) continueDraft() (tea.Model, tea.Cmd) {
	if m.openEmail == nil {
		return m, nil
	}
	// Large mail leaves big attachments on the server (Data nil). Download
	// each one first — writing nil Data would attach a 0-byte file and the
	// requeue cleanup would then trash the good original.
	for i, a := range m.openAttachments {
		if attachmentOnServer(a) {
			m.status = downloadingStatus(a)
			m.isError = false
			return m, m.fetchAttachmentCmd(i, "draft")
		}
	}
	e := m.openEmail
	// Track the original when it is a WORKING COPY — a queued send-later
	// message or a saved draft. A successful re-save/schedule/send replaces
	// it; regular emails opened with E are never deleted.
	if !e.SendAt.IsZero() || e.Folder == m.cfg.Folders.Drafts {
		m.requeue = requeueRef{uid: e.UID, folder: e.Folder, account: m.activeAccount().Name}
	} else {
		m.requeue = requeueRef{}
	}
	to := e.To
	cc := e.CC
	bcc := e.BCC
	from := e.From
	subject := e.Subject

	// Pre-fill compose fields so viewCompose shows them
	m.compose.reset()
	if idx := m.matchFromAddress(from); idx >= 0 {
		m.presendFromI = idx
	} else {
		m.presendFromI = m.defaultFromIndex()
	}
	m.compose.to.SetValue(to)
	m.compose.cc.SetValue(cc)
	m.compose.bcc.SetValue(bcc)
	m.compose.subject.SetValue(subject)
	if cc != "" || bcc != "" {
		m.compose.extraVisible = true
	}
	m.compose.step = 3 // jump past header steps to subject-done state
	if len(m.openAttachments) > 0 {
		paths, err := writeAttachmentsTemp(m.openAttachments)
		if err != nil {
			m.status = "continueDraft attachments: " + err.Error()
			m.isError = true
			return m, nil
		}
		m.attachments = paths
	} else {
		m.attachments = nil
	}

	// Build temp file with prelude + existing body.
	// No signature — the draft body already contains it from the first compose.
	// Re-inject saved attachments as # [attach] lines under the headers so the
	// user sees them at a glance.
	prelude := injectAttachmentsIntoPrelude(editor.Prelude(to, cc, bcc, m.presendFrom(), subject, ""), m.attachments)
	body := m.openBody

	f, err := os.CreateTemp(neomdTempDir(), "neomd-*.md")
	if err != nil {
		m.status = "continueDraft: " + err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(prelude + body) //nolint
	f.Close()

	cmd := editor.Command(tmpPath)
	draftBackups := m.cfg.UI.DraftBackups()
	m.state = stateCompose
	m.status = ""
	m.isError = false
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		if execErr != nil {
			return editorDoneMsg{err: execErr}
		}
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			return editorDoneMsg{err: readErr}
		}
		if string(raw) == prelude+body {
			return editorDoneMsg{aborted: true, body: string(raw)}
		}
		return parseEditorDone(string(raw), false, to, cc, bcc, m.presendFrom(), subject)
	})
}

func (m Model) updateCompose(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.pendingDiscard {
		switch msg.String() {
		case "y":
			m.pendingDiscard = false
			m.reopenEditor = false
			m.reopenRaw = ""
			m.pendingIsReply = false
			m.requeue = requeueRef{}
			m.attachments = nil
			m.pendingSend = nil
			m.state = stateInbox
			m.status = "Discarded. Use :recover to reopen the latest backup if needed."
			m.isError = false
			return m, nil
		case "n", "esc":
			reopen, raw := m.reopenEditor, m.reopenRaw
			m.cancelDiscardConfirm()
			if reopen {
				if strings.TrimSpace(raw) == "" {
					// The user emptied the file; rebuild the prelude from the form.
					return m.launchEditorCmd()
				}
				return m.launchEditorRawCmd(raw)
			}
			return m, nil
		default:
			return m, nil
		}
	}

	switch msg.String() {
	case "esc":
		if m.compose.fromPresend {
			// User cancelled CC/BCC edit — just return to pre-send unchanged.
			m.compose.fromPresend = false
			m.compose.extraVisible = false
			m.state = statePresend
			return m, nil
		}
		if m.hasComposeDraft() {
			m.beginDiscardConfirm()
			return m, nil
		}
		m.state = stateInbox
		m.status = "Cancelled."
		return m, nil
	case "ctrl+t":
		return m.launchAttachPickerCmd()
	case "ctrl+f":
		froms := m.presendFroms()
		if len(froms) <= 1 {
			m.status = "Only one From address configured. Add another account or [[senders]] alias to cycle."
			return m, nil
		}
		m.presendFromI = (m.presendFromI + 1) % len(froms)
		return m, nil
	}
	if m.status != "" {
		m.status = ""
		m.isError = false
	}

	var cmd tea.Cmd
	var launch bool
	m.compose, cmd, launch = m.compose.update(msg)
	if launch {
		if m.compose.fromPresend && m.pendingSend != nil {
			// Returning from CC/BCC-only edit: patch pendingSend and go back to pre-send.
			m.pendingSend.cc = m.compose.cc.Value()
			m.pendingSend.bcc = m.compose.bcc.Value()
			m.compose.fromPresend = false
			m.compose.extraVisible = false
			m.state = statePresend
			if v := m.validatePendingSend(m.pendingSend); v.HasErrors() {
				m.status = "Cannot send: " + v.Summary()
				m.isError = true
			} else {
				m.status = ""
				m.isError = false
			}
			return m, nil
		}
		return m.launchEditorCmd()
	}
	return m, cmd
}

// updatePresend handles keys in the pre-send review screen.
// a = attach, enter = send, e = re-open editor, D = remove last attachment, esc = cancel
func (m Model) updatePresend(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	ps := m.pendingSend
	if ps == nil {
		m.state = stateInbox
		return m, nil
	}
	if m.sending {
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		return m, nil
	}
	if m.pendingDiscard {
		switch msg.String() {
		case "y":
			m.pendingDiscard = false
			m.pendingIsReply = false
			m.requeue = requeueRef{}
			m.attachments = nil
			m.pendingSend = nil
			m.state = stateInbox
			m.status = "Discarded. Use :recover to reopen the latest backup if needed."
			m.isError = false
			return m, nil
		case "n", "esc":
			m.cancelDiscardConfirm()
			return m, nil
		default:
			return m, nil
		}
	}
	// AI prompt input mode: typed when user pressed `i`. Enter submits
	// (empty → interactive, non-empty → templated into [ai].args). Esc
	// cancels back to the normal pre-send screen.
	if m.aiPromptActive {
		switch msg.String() {
		case "esc":
			m.aiPromptActive = false
			return m, nil
		case "enter":
			prompt := strings.TrimSpace(m.aiPromptInput.Value())
			m.aiPromptActive = false
			return m.launchAIHandoffCmd(ps, prompt)
		}
		var cmd tea.Cmd
		m.aiPromptInput, cmd = m.aiPromptInput.Update(msg)
		return m, cmd
	}
	// Send-later time prompt: typed when the user pressed `l`. Enter queues
	// the message in the Scheduled folder; esc cancels back to pre-send.
	if m.sendLaterActive {
		switch msg.String() {
		case "esc":
			m.sendLaterActive = false
			return m, nil
		case "enter":
			at, err := schedule.ParseSendAt(m.sendLaterInput.Value(), time.Now())
			if err != nil {
				m.sendLaterInput.SetValue("")
				m.sendLaterInput.Placeholder = err.Error()
				return m, nil
			}
			m.sendLaterActive = false
			m.sending = true
			m.sendingLabel = "Scheduling…"
			m.status = "Scheduling…"
			m.isError = false
			from := m.presendFrom()
			smtpAcct := m.presendSMTPAccount()
			attachments := append([]string(nil), m.attachments...)
			includeHTMLSig, cleanBody := markHTMLSignaturePosition(ps.body)
			return m, tea.Batch(m.spinner.Tick, m.scheduleSendCmd(smtpAcct, from, ps.to, ps.cc, ps.bcc, ps.subject, cleanBody, attachments, includeHTMLSig, ps.inReplyTo, ps.references, at))
		}
		var cmd tea.Cmd
		m.sendLaterInput, cmd = m.sendLaterInput.Update(msg)
		return m, cmd
	}
	if msg.String() == m.sendKey() {
		if v := m.validatePendingSend(ps); v.HasErrors() {
			m.status = "Cannot send: " + v.Summary()
			m.isError = true
			return m, nil
		}
		// Stay on statePresend with pendingSend/attachments/reply tracking
		// intact until sendDoneMsg succeeds — if SMTP rejects a recipient
		// (e.g. 550), the error stays visible in red right here and the user
		// can press `e` to fix and resend without losing the email.
		m.sending = true
		m.sendingLabel = "Sending…"
		m.status = "Sending…"
		m.isError = false
		from := m.presendFrom()
		smtpAcct := m.presendSMTPAccount()
		attachments := append([]string(nil), m.attachments...)
		replyUID, replyFolder := ps.replyToUID, ps.replyToFolder
		// Extract [html-signature] marker from body now (right before sending)
		includeHTMLSig, cleanBody := extractHTMLSignatureMarker(ps.body)
		// Route to Listmonk if the To address matches a configured trigger.
		if m.cfg.ListmonkEnabled() {
			triggers := m.listmonkTriggers()
			if listIDs := listmonk.ResolveListIDs(triggers, ps.to); len(listIDs) > 0 {
				templateID := listmonk.ResolveTemplateID(triggers, ps.to)
				return m, tea.Batch(m.spinner.Tick, m.sendListmonkCmd(ps.subject, cleanBody, listIDs, templateID))
			}
		}
		_, sigBody := markHTMLSignaturePosition(ps.body)
		return m, tea.Batch(m.spinner.Tick, m.sendEmailCmd(smtpAcct, from, ps.to, ps.cc, ps.bcc, ps.subject, sigBody, attachments, includeHTMLSig, replyUID, replyFolder, ps.replyToAccount, ps.inReplyTo, ps.references))
	}

	// Keymap dispatch (pre-send context): the send key itself is checked
	// above (configurable via [ui].send_key).
	action, _ := m.keymapOr().Match(CtxPresend, msg.String())
	switch {
	case action == actCycleFrom:
		froms := m.presendFroms()
		if ps.invalidFrom != "" {
			// Clear unrecognized From back to a valid configured identity.
			ps.invalidFrom = ""
			if len(froms) > 1 {
				m.presendFromI = (m.presendFromI + 1) % len(froms)
			}
			if v := m.validatePendingSend(ps); v.HasErrors() {
				m.status = "Cannot send: " + v.Summary()
				m.isError = true
			} else {
				m.status = ""
				m.isError = false
			}
			return m, nil
		}
		if len(froms) <= 1 {
			m.status = "Only one From address configured. Add another account or [[senders]] alias to cycle."
			return m, nil
		}
		m.presendFromI = (m.presendFromI + 1) % len(froms)
		return m, nil
	case action == actAttach:
		return m.launchAttachPickerCmd()
	case action == actRemoveAttachment:
		if len(m.attachments) > 0 {
			m.attachments = m.attachments[:len(m.attachments)-1]
		}
		return m, nil
	case action == actEditBody:
		// Re-open the editor with the current body for further edits
		// (preserving any invalid From or malformed header lines to fix).
		m.state = stateCompose
		m.pendingSend = nil
		m.compose.to.SetValue(ps.to)
		m.compose.cc.SetValue(ps.cc)
		m.compose.bcc.SetValue(ps.bcc)
		m.compose.subject.SetValue(ps.subject)
		if ps.cc != "" || ps.bcc != "" {
			m.compose.extraVisible = true
		}
		return m.launchEditorContentCmd(m.presendPrelude(ps)+ps.body, ps.to, ps.cc, ps.bcc, ps.subject)
	case action == actSpellCheck:
		// Open in nvim with spell checking, cursor on first error.
		return m.launchSpellCheckCmd(ps)
	case action == actAiHandoff:
		// AI handoff: prompt for a one-line instruction, then spawn
		// [ai].command. Empty input → interactive mode (no {prompt}
		// substitution); a typed instruction (e.g. "fix grammar") gets
		// templated into [ai].args via {prompt} so e.g. claude can run
		// non-interactively as `claude -p "fix grammar" <draft>`.
		if strings.TrimSpace(m.cfg.AI.Command) == "" {
			m.status = "AI handoff: set [ai].command in config.toml (e.g. command = \"claude\")"
			return m, nil
		}
		ti := textinput.New()
		ti.Placeholder = "fix grammar  (Enter to run · empty = interactive · esc to cancel)"
		ti.CharLimit = 200
		ti.Focus()
		m.aiPromptInput = ti
		m.aiPromptActive = true
		return m, nil
	case action == actSaveDraft:
		// Save to Drafts without sending. Block if malformed `# [neomd:...`
		// header lines exist so their text cannot be silently dropped on save.
		if len(ps.invalidHeaders) > 0 {
			m.status = "Cannot save draft: fix malformed header(s) first (press e) so nothing is lost"
			m.isError = true
			return m, nil
		}
		return m, m.saveDraftCmd(m.presendIMAPClient(), m.presendFrom(), ps.to, ps.cc, ps.bcc, ps.subject, ps.body, m.attachments)
	case action == actSendLater:
		// Send later: prompt for a delivery time. The message is queued in
		// the Scheduled folder and delivered by the headless daemon.
		if v := m.validatePendingSend(ps); v.HasErrors() {
			m.status = "Cannot schedule: " + v.Summary()
			m.isError = true
			return m, nil
		}
		if m.cfg.ListmonkEnabled() && len(listmonk.ResolveListIDs(m.listmonkTriggers(), ps.to)) > 0 {
			m.status = "Send later is not available for Listmonk campaigns — Listmonk already schedules with its own delay."
			m.isError = true
			return m, nil
		}
		ti := textinput.New()
		ti.Placeholder = "+2h · 17:30 · tomorrow 09:00 · 2026-08-25 17:30"
		ti.CharLimit = 40
		ti.Focus()
		m.sendLaterInput = ti
		m.sendLaterActive = true
		return m, nil
	case action == actToggleCcBcc:
		// Toggle CC/BCC fields — show input prompts to add/edit them.
		m.compose.extraVisible = !m.compose.extraVisible
		if m.compose.extraVisible {
			// Pre-fill from pending data so the user can edit.
			m.compose.to.SetValue(ps.to)
			m.compose.subject.SetValue(ps.subject)
			m.compose.cc.SetValue(ps.cc)
			m.compose.bcc.SetValue(ps.bcc)
			m.compose.showStartIfLong()
			m.compose.step = stepCC
			m.compose.cc.Focus()
			m.compose.fromPresend = true
			m.state = stateCompose
		}
		return m, nil
	case action == actDiscard:
		m.beginDiscardConfirm()
		return m, nil
	case action == actPreview:
		return m.previewInBrowser()
	case action == actDiscard:
		m.beginDiscardConfirm()
		return m, nil
	}
	if m.status != "" && !m.isError {
		m.status = ""
	}
	return m, nil
}

// launchSpellCheckCmd opens the composed email body in nvim with spell checking
// enabled and the cursor positioned on the first misspelled word.
// On return, the (possibly corrected) body replaces the pre-send body.
func (m Model) launchSpellCheckCmd(ps *pendingSendData) (tea.Model, tea.Cmd) {
	content := m.presendPrelude(ps) + ps.body

	f, err := os.CreateTemp(neomdTempDir(), "neomd-*.md")
	if err != nil {
		m.status = "spellcheck: " + err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(content) //nolint
	f.Close()

	// Open nvim with spell on and jump to first misspelled word.
	// VimEnter + defer_fn ensures spell activates AFTER all plugins load.
	cmd := exec.Command(
		"nvim",
		"-c", `autocmd VimEnter * ++once lua vim.defer_fn(function() vim.wo.spell = true; vim.bo.spelllang = "en_us,de"; vim.cmd("normal! gg]s") end, 100)`,
		tmpPath,
	)
	m.state = stateCompose
	draftBackups := m.cfg.UI.DraftBackups()
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		if execErr != nil {
			return editorDoneMsg{err: execErr}
		}
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			return editorDoneMsg{err: readErr}
		}
		return parseEditorDone(string(raw), false, ps.to, ps.cc, ps.bcc, m.presendFrom(), ps.subject)
	})
}

// launchAIHandoffCmd writes the current draft to a temp markdown file and
// spawns [ai].command against it. Same temp-file round-trip as the editor and
// spell-check flows: on exit, the file is re-parsed and the draft body is
// replaced. The configured command receives the file path as its final
// argument so e.g. `claude` or `codex` work the same as `nvim`.
//
// `prompt` is the optional one-line instruction the user typed after `i`.
// Any `{prompt}` placeholder in [ai].args is replaced by it so non-interactive
// CLIs can run directly, e.g. with [ai].args = ["-p", "{prompt}"] and
// prompt = "fix grammar" the spawn becomes `claude -p "fix grammar" <file>`.
// Empty prompt → no substitution → interactive mode (current behaviour).
func (m Model) launchAIHandoffCmd(ps *pendingSendData, prompt string) (tea.Model, tea.Cmd) {
	content := m.presendPrelude(ps) + ps.body

	f, err := os.CreateTemp(neomdTempDir(), "neomd-ai-*.md")
	if err != nil {
		m.status = "AI handoff: " + err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(content) //nolint
	f.Close()

	// Expand {prompt} and {file} placeholders. {file} is the basename only
	// (claude/codex/aichat take files via prompt mention, not positional);
	// the directory containing the file becomes the spawned command's cwd
	// just below so the AI tool's built-in file-edit tool can reach it
	// without --add-dir or absolute paths.
	filename := filepath.Base(tmpPath)
	args := make([]string, 0, len(m.cfg.AI.Args))
	for _, a := range m.cfg.AI.Args {
		hadPromptPlaceholder := strings.Contains(a, "{prompt}")
		s := strings.ReplaceAll(a, "{prompt}", prompt)
		s = strings.ReplaceAll(s, "{file}", filename)
		// Empty input + arg that was just `{prompt}` → drop the arg so the
		// spawn becomes `claude` rather than `claude ""`. (An arg that
		// contained both `{prompt}` and `{file}`, like the default, is
		// non-empty after {file} expansion and survives.)
		if hadPromptPlaceholder && s == "" {
			continue
		}
		args = append(args, s)
	}
	cmd := exec.Command(m.cfg.AI.Command, args...)
	cmd.Dir = filepath.Dir(tmpPath)
	m.state = stateCompose
	draftBackups := m.cfg.UI.DraftBackups()
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		// Read the temp file regardless of exit code. AI CLIs typically exit
		// non-zero on Ctrl+C (130 = SIGINT), and that's the documented "quit
		// to return" path — treating it as an error would clear attachments
		// and bounce the user back to the inbox via editorDoneMsg{err}. The
		// file we wrote at launch is still there even if the tool exited
		// cleanly without touching it; parsing then yields the original draft.
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			// Surface the exec error too if both happened — useful for
			// diagnosing missing-binary cases ([ai].command typo).
			err := readErr
			if execErr != nil {
				err = fmt.Errorf("%w (ai exec: %v)", readErr, execErr)
			}
			return editorDoneMsg{err: err}
		}
		from := m.presendFrom()
		if ps.invalidFrom != "" {
			from = ps.invalidFrom
		}
		return parseEditorDone(string(raw), true, ps.to, ps.cc, ps.bcc, from, ps.subject)
	})
}

// previewInBrowser renders the composed email as HTML (same pipeline as sending)
// and opens it in $BROWSER so the user can verify images and formatting.
func (m Model) previewInBrowser() (tea.Model, tea.Cmd) {
	ps := m.pendingSend
	if ps == nil {
		return m, nil
	}

	// Extract [html-signature] marker the same way as the send path
	// so the preview matches what recipients will actually receive
	includeHTMLSig, cleanBody := markHTMLSignaturePosition(ps.body)

	htmlBody, err := render.ToHTML(cleanBody)
	if err != nil {
		m.status = "preview: " + err.Error()
		m.isError = true
		return m, nil
	}

	// Place the HTML signature exactly like the send path (marker position,
	// else before </body>); always strips the placeholder.
	htmlSig := ""
	if includeHTMLSig {
		htmlSig = m.cfg.Signature(m.presendSMTPAccount()).HTML
	}
	htmlBody = smtp.InjectHTMLSignature(htmlBody, htmlSig)

	// Convert absolute image paths to file:// URLs so the browser can display them.
	// goldmark renders ![](/abs/path) as <img src="/abs/path"> which browsers
	// treat as server-relative; file:///abs/path loads from disk.
	htmlBody = strings.ReplaceAll(htmlBody, `src="/`, `src="file:///`)

	f, err := os.CreateTemp(neomdTempDir(), "neomd-preview-*.html")
	if err != nil {
		m.status = "preview: " + err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(htmlBody) //nolint
	f.Close()

	browser := os.Getenv("BROWSER")
	if browser == "" {
		browser = "xdg-open"
	}

	m.status = "Preview opened in browser."
	return m, func() tea.Msg {
		cmd := exec.Command(browser, tmpPath)
		_ = cmd.Start()
		safeGo(func() {
			time.Sleep(15 * time.Second)
			os.Remove(tmpPath)
		})
		return nil
	}
}

func (m Model) saveDraftCmd(imapCli *imap.Client, from, to, cc, bcc, subject, body string, attachments []string) tea.Cmd {
	folder := m.cfg.Folders.Drafts
	return func() tea.Msg {
		raw, err := smtp.BuildDraftMessage(from, to, cc, bcc, subject, body, attachments)
		if err != nil {
			return saveDraftDoneMsg{err: err}
		}
		err = imapCli.SaveDraft(nil, folder, raw)
		return saveDraftDoneMsg{err: err}
	}
}

func (m Model) launchEditorCmd() (tea.Model, tea.Cmd) {
	m.pendingIsReply = false
	m.requeue = requeueRef{}
	to := m.compose.to.Value()
	cc := m.compose.cc.Value()
	bcc := mergeAutoBCC(m.compose.bcc.Value(), m.cfg.AutoBCC)
	subject := m.compose.subject.Value()
	// Consume any mailto body (pre-filled from --mailto flag).
	mailtoBody := m.mailtoBody
	m.mailtoBody = ""

	// When a mailto body is present, insert it before the signature so
	// the signature always appears at the bottom of the composed message.
	acct := m.presendSMTPAccount()
	sig := m.cfg.Signature(acct).Text
	var prelude string
	if mailtoBody != "" {
		// Build headers without signature, append body, then signature.
		prelude = editor.Prelude(to, cc, bcc, m.presendFrom(), subject, "")
		prelude += mailtoBody
		if sig != "" {
			prelude += "\n\n--  \n" + sig + "\n"
		}
	} else {
		prelude = editor.Prelude(to, cc, bcc, m.presendFrom(), subject, sig)
	}
	// Re-inject attachments added via ctrl+t in the compose form so the
	// editor body is the source of truth (editorDoneMsg replaces, not appends).
	prelude = injectAttachmentsIntoPrelude(prelude, m.attachments)

	// Write temp file
	f, err := os.CreateTemp(neomdTempDir(), "neomd-*.md")
	if err != nil {
		m.status = err.Error()
		m.isError = true
		m.state = stateInbox
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(prelude) //nolint
	f.Close()

	cmd := editor.Command(tmpPath)
	draftBackups := m.cfg.UI.DraftBackups()
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		if execErr != nil {
			return editorDoneMsg{err: execErr}
		}
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			return editorDoneMsg{err: readErr}
		}
		if string(raw) == prelude {
			return editorDoneMsg{aborted: true, body: string(raw)}
		}
		return parseEditorDone(string(raw), false, to, cc, bcc, m.presendFrom(), subject)
	})
}

// launchEditorWithBodyCmd re-opens the editor with an existing body (e.g. from
// the pre-send screen). The prelude is built from the provided headers (no
// signature — it is already in the body from the first compose).
func (m Model) launchEditorWithBodyCmd(to, cc, bcc, subject, body string) (tea.Model, tea.Cmd) {
	prelude := injectAttachmentsIntoPrelude(editor.Prelude(to, cc, bcc, m.presendFrom(), subject, ""), m.attachments)
	return m.launchEditorContentCmd(prelude+body, to, cc, bcc, subject)
}

// launchEditorRawCmd reopens the editor on a previous editor file verbatim
// (discard prompt → n after an unchanged/empty exit). Header fallbacks come
// from the file itself.
func (m Model) launchEditorRawCmd(raw string) (tea.Model, tea.Cmd) {
	to, cc, bcc, _, subject, _ := editor.ParseHeaders(raw)
	return m.launchEditorContentCmd(raw, to, cc, bcc, subject)
}

// launchEditorContentCmd writes content to a neomd-*.md temp file and runs
// $EDITOR on it. to/cc/bcc/subject fill in any header the saved file lacks.
func (m Model) launchEditorContentCmd(content, to, cc, bcc, subject string) (tea.Model, tea.Cmd) {
	f, err := os.CreateTemp(neomdTempDir(), "neomd-*.md")
	if err != nil {
		m.status = err.Error()
		m.isError = true
		m.state = stateInbox
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(content) //nolint
	f.Close()

	cmd := editor.Command(tmpPath)
	draftBackups := m.cfg.UI.DraftBackups()
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		if execErr != nil {
			return editorDoneMsg{err: execErr}
		}
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			return editorDoneMsg{err: readErr}
		}
		if string(raw) == content {
			return editorDoneMsg{aborted: true, body: string(raw)}
		}
		return parseEditorDone(string(raw), false, to, cc, bcc, m.presendFrom(), subject)
	})
}

// launchAttachPickerCmd suspends the TUI, launches yazi (or $NEOMD_FILE_PICKER)
// with --chooser-file, and returns selected paths as attachPickDoneMsg.
// Falls back to a no-op status message if no picker is available.
func (m Model) launchAttachPickerCmd() (tea.Model, tea.Cmd) {
	picker := os.Getenv("NEOMD_FILE_PICKER")
	if picker == "" {
		if _, err := exec.LookPath("yazi"); err == nil {
			picker = "yazi"
		}
	}
	if picker == "" {
		m.status = "No file picker found. Set $NEOMD_FILE_PICKER or install yazi."
		return m, nil
	}

	chooserFile, err := os.CreateTemp(neomdTempDir(), "neomd-pick-*.txt")
	if err != nil {
		m.status = "attach: " + err.Error()
		return m, nil
	}
	chooserPath := chooserFile.Name()
	chooserFile.Close()

	args := []string{"--chooser-file", chooserPath}
	// Start yazi in the folder of the last picked attachment. Only for yazi:
	// a custom $NEOMD_FILE_PICKER may not accept a positional directory.
	if filepath.Base(picker) == "yazi" {
		if dir := readAttachLastDir(config.AttachLastDirPath()); dir != "" {
			args = append(args, dir)
		}
	}
	cmd := exec.Command(picker, args...)
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		defer os.Remove(chooserPath)
		if execErr != nil {
			return attachPickDoneMsg{}
		}
		raw, _ := os.ReadFile(chooserPath)
		var paths []string
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if l := strings.TrimSpace(line); l != "" {
				paths = append(paths, l)
			}
		}
		return attachPickDoneMsg{paths: paths}
	})
}

func (m Model) launchReplyCmd() (tea.Model, tea.Cmd) {
	return m.launchReplyWithCC("", false)
}

func (m Model) launchReplyAllCmd() (tea.Model, tea.Cmd) {
	return m.launchReplyWithCC("", true)
}

func (m Model) enterReactionMode(e *imap.Email) (tea.Model, tea.Cmd) {
	m.prevState = m.state
	m.state = stateReaction
	m.reactionEmail = e
	m.reactionSelected = 0
	m.pendingReaction = false

	// Pre-select the correct From address (same logic as reply)
	m.presendFromI = m.replyFromIndex(e)

	return m, nil
}

func (m Model) launchForwardCmd() (tea.Model, tea.Cmd) {
	m.pendingIsReply = false
	m.requeue = requeueRef{}
	e := m.openEmail
	if e == nil {
		return m, nil
	}
	subject := e.Subject
	bcc := mergeAutoBCC("", m.cfg.AutoBCC)
	prelude := editor.ForwardPreludeWithBCC(bcc, subject, m.presendFrom(), e.From, e.Date.Format("Mon, 02 Jan 2006 15:04:05 -0700"), e.To, m.quotedBody())

	f, err := os.CreateTemp(neomdTempDir(), "neomd-*.md")
	if err != nil {
		m.status = err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(prelude) //nolint
	f.Close()

	cmd := editor.Command(tmpPath)
	draftBackups := m.cfg.UI.DraftBackups()
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		if execErr != nil {
			return editorDoneMsg{err: execErr}
		}
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			return editorDoneMsg{err: readErr}
		}
		if string(raw) == prelude {
			return editorDoneMsg{aborted: true, body: string(raw)}
		}
		return parseEditorDone(string(raw), false, "", "", bcc, m.presendFrom(), subject)
	})
}

// launchReplyWithCC is the shared implementation for r (reply) and R (reply-all).
func (m Model) launchReplyWithCC(extraCC string, replyAll bool) (tea.Model, tea.Cmd) {
	e := m.openEmail

	// Auto-select the From address that matches the email's To/CC field.
	// E.g. if email was sent to simon@ssp.sh, reply from simon@ssp.sh.
	// For my own mail the address is in From instead; no match → default_from.
	m.presendFromI = m.replyFromIndex(e)

	to, cc := m.replyRecipients(e, replyAll)

	subject := e.Subject
	low := strings.ToLower(subject)
	hasReplyPrefix := strings.HasPrefix(low, "re:") ||
		strings.HasPrefix(low, "aw:") ||
		strings.HasPrefix(low, "sv:") ||
		strings.HasPrefix(low, "vs:")
	if !hasReplyPrefix {
		subject = "Re: " + subject
	}

	if extraCC != "" {
		if cc != "" {
			cc += ", " + extraCC
		} else {
			cc = extraCC
		}
	}

	bcc := mergeAutoBCC("", m.cfg.AutoBCC)
	prelude := editor.ReplyPreludeWithBCC(to, cc, bcc, subject, m.presendFrom(), e.From, e.Date.Local(), m.quotedBody())

	m.pendingIsReply = true
	m.requeue = requeueRef{}
	f, err := os.CreateTemp(neomdTempDir(), "neomd-*.md")
	if err != nil {
		m.status = err.Error()
		m.isError = true
		return m, nil
	}
	tmpPath := f.Name()
	f.WriteString(prelude) //nolint
	f.Close()

	cmd := editor.Command(tmpPath)
	draftBackups := m.cfg.UI.DraftBackups()
	return m, tea.ExecProcess(cmd, func(execErr error) tea.Msg {
		backupDraft(tmpPath, draftBackups)
		defer os.Remove(tmpPath)
		if execErr != nil {
			return editorDoneMsg{err: execErr}
		}
		raw, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			return editorDoneMsg{err: readErr}
		}
		if string(raw) == prelude {
			return editorDoneMsg{aborted: true, body: string(raw)}
		}
		return parseEditorDone(string(raw), false, to, cc, bcc, m.presendFrom(), subject)
	})
}

// ownAddrs returns every address that counts as "me": IMAP logins
// (account.User), account From addresses and [[senders]] aliases. Built from
// both User and From to handle setups where they differ
// (e.g., user123@provider vs simon@domain). Keys are lowercase bare addresses.
func (m Model) ownAddrs() map[string]bool {
	own := make(map[string]bool)
	for _, acc := range m.accounts {
		own[strings.ToLower(extractEmailAddr(acc.User))] = true
	}
	for _, from := range m.presendFroms() {
		own[strings.ToLower(extractEmailAddr(from))] = true
	}
	delete(own, "")
	return own
}

// isOwnAddr reports whether addr ("Name <a@b>" or bare) is one of mine:
// an ownAddrs() entry or an `alternative_emails` match (root-level or
// per-account: catch-alls, role addresses that are not a send-as From).
func (m Model) isOwnAddr(addr string) bool {
	bare := strings.ToLower(extractEmailAddr(addr))
	if bare == "" {
		return false
	}
	if m.ownAddrs()[bare] {
		return true
	}
	for _, acc := range m.accounts {
		if acc.MatchesAlternative(bare) {
			return true
		}
	}
	return m.cfg.MatchesAlternative(bare)
}

// isOwnMessage reports whether e is a mail *I* wrote to someone else, so a
// reply must go back to its recipients rather than to its sender (me).
//
// True when the mail lives in the Sent folder, or when its From is one of my
// addresses and at least one To recipient is not. Decided per message, never
// from the active tab: the conversation view (T) and merges pull Sent
// messages into Inbox threads, and my own mails may be archived or live in a
// differently named Sent folder on another provider.
//
// Mail between my own addresses (one account to another, or me-to-me) that is
// not in Sent is read in the *receiving* inbox, so it is treated as received:
// reply goes back to the sending address, from the address that got it.
func (m Model) isOwnMessage(e *imap.Email) bool {
	if e == nil {
		return false
	}
	if m.cfg != nil && m.cfg.Folders.Sent != "" && e.Folder == m.cfg.Folders.Sent {
		return true
	}
	if !m.isOwnAddr(e.From) {
		return false
	}
	for _, addr := range splitAddrs(e.To) {
		if a := strings.TrimSpace(addr); a != "" && !m.isOwnAddr(a) {
			return true
		}
	}
	return false
}

// replyRecipients computes the To and Cc for a reply (r) or reply-all (ctrl+r).
//
// Received mail: To = Reply-To (else From); reply-all Cc = original To + Cc
// minus every own address.
//
// Mail I sent (see isOwnMessage): From/Reply-To are me, so replying must go
// back to the people I wrote to: To = original To; reply-all Cc = original Cc
// minus own addresses. Without this, replying to my own mail would address the
// reply to myself and demote the real recipient to Cc.
func (m Model) replyRecipients(e *imap.Email, replyAll bool) (to, cc string) {
	own := m.isOwnMessage(e)

	if own {
		to = e.To
	} else {
		// Use Reply-To if present, else From
		to = e.ReplyTo
		if to == "" {
			to = e.From
		}
	}

	if !replyAll {
		return to, ""
	}

	src := e.To + "," + e.CC
	if own {
		src = e.CC // original To already went into `to`
	}
	var parts []string
	for _, addr := range splitAddrs(src) {
		if a := strings.TrimSpace(addr); a != "" && !m.isOwnAddr(a) {
			parts = append(parts, a)
		}
	}
	return to, strings.Join(parts, ", ")
}

// matchFromIndex returns the presendFroms() index whose email address matches
// one of the addresses in the email's To or CC fields. Returns -1 if no match.
// This auto-selects the correct From when replying to an email sent to an alias.
//
// To outranks Cc: if I am addressed at one identity and only copied at
// another, the reply goes out from the addressed one. Within a field, the
// first configured identity wins (accounts first, then senders).
func (m Model) matchFromIndex(toField, ccField string) int {
	froms := m.presendFroms()
	for _, field := range []string{toField, ccField} {
		recipients := make(map[string]bool)
		for _, addr := range splitAddrs(field) {
			if a := strings.ToLower(extractEmailAddr(addr)); a != "" {
				recipients[a] = true
			}
		}
		if len(recipients) == 0 {
			continue
		}
		for i, from := range froms {
			if recipients[strings.ToLower(extractEmailAddr(from))] {
				return i
			}
		}
		// No send-as address received it — maybe an account's
		// alternative_emails did (catch-all / role address). Accounts come
		// first in presendFroms(), so the account index is the From index.
		for i, acc := range m.accounts {
			for r := range recipients {
				if acc.MatchesAlternative(r) {
					return i
				}
			}
		}
		// Root-level alternative_emails: mine, but tied to no account →
		// default_from.
		for r := range recipients {
			if m.cfg.MatchesAlternative(r) {
				return m.defaultFromIndex()
			}
		}
	}
	return -1
}

// replyFromIndex picks the From for a reply/reaction to e: the address that
// received the mail (or sent it, for my own mail — see matchFromForReply),
// else default_from. Never "whatever was selected last": a reply to a mail
// that reached an unknown address used to go out from the previous
// compose's account.
func (m Model) replyFromIndex(e *imap.Email) int {
	if idx := m.matchFromForReply(e); idx >= 0 {
		return idx
	}
	return m.defaultFromIndex()
}

// matchFromForReply picks the right From index for a reply. For a mail I
// sent (see isOwnMessage) my address lives in e.From (e.To is the original
// recipient); for received mail it lives in e.To/CC. Decided per message, not
// per active tab, so my own mails inside Inbox threads reply from the same
// address they were sent from.
func (m Model) matchFromForReply(e *imap.Email) int {
	if e == nil {
		return -1
	}
	if m.isOwnMessage(e) {
		if idx := m.matchFromIndex(e.From, ""); idx >= 0 {
			return idx
		}
	}
	return m.matchFromIndex(e.To, e.CC)
}

func (m Model) matchFromAddress(from string) int {
	target := strings.ToLower(extractEmailAddr(from))
	if target == "" {
		return -1
	}
	for i, candidate := range m.presendFroms() {
		if strings.ToLower(extractEmailAddr(candidate)) == target {
			return i
		}
	}
	return -1
}

// extractEmailAddr returns the bare email address from "Name <addr>" or "addr".
// mergeAutoBCC appends autoBCC to the existing bcc field, deduped by email
// address. Returns bcc unchanged when autoBCC is empty or already present.
func mergeAutoBCC(bcc, autoBCC string) string {
	autoBCC = strings.TrimSpace(autoBCC)
	if autoBCC == "" {
		return bcc
	}
	autoAddr := strings.ToLower(extractEmailAddr(autoBCC))
	for _, p := range strings.Split(bcc, ",") {
		if strings.ToLower(extractEmailAddr(strings.TrimSpace(p))) == autoAddr {
			return bcc
		}
	}
	if strings.TrimSpace(bcc) == "" {
		return autoBCC
	}
	return bcc + ", " + autoBCC
}

func extractEmailAddr(s string) string {
	if i := strings.IndexByte(s, '<'); i >= 0 {
		if j := strings.IndexByte(s, '>'); j > i {
			return strings.TrimSpace(s[i+1 : j])
		}
	}
	return strings.TrimSpace(s)
}

// domainEntry returns the lowercased "@domain.tld" form of from for use as a
// screener list entry, or an empty string if the address has no '@' part.
func domainEntry(from string) string {
	addr := strings.ToLower(extractEmailAddr(from))
	if i := strings.IndexByte(addr, '@'); i >= 0 {
		return addr[i:]
	}
	return ""
}

// extractName extracts the name part from "Name <email@example.com>" format.
// Returns empty string if there's no name part.
func extractName(s string) string {
	if i := strings.IndexByte(s, '<'); i >= 0 {
		name := strings.TrimSpace(s[:i])
		// Remove quotes if present
		name = strings.Trim(name, "\"")
		return name
	}
	return ""
}

// splitAddrs splits a comma-separated address list, skipping empty entries.
func splitAddrs(s string) []string {
	var out []string
	for _, a := range strings.Split(s, ",") {
		if t := strings.TrimSpace(a); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// imageExts are file extensions treated as inline images (embedded via CID in HTML).
var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true,
	".gif": true, ".webp": true, ".svg": true,
}

// stripPrelude removes the leading # [neomd: ...] header block (both valid
// headers and any malformed header attempts recorded in InvalidLines) that
// Prelude() and ReplyPrelude() prepend to compose temp files as editor hints.
// These must not appear in sent mail — they're stripped here before the body
// reaches smtp.BuildMessage.
func stripPrelude(body string) string {
	stripped := editor.ParseHeadersStrict(body).Body
	lines := strings.Split(stripped, "\n")
	// Drop leading blank lines left after removing the header block.
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

// injectAttachmentsIntoPrelude inserts # [attach] /path lines into an existing
// prelude string, right after the # [neomd: subject: …] line and before the
// blank-line separator that ends the header block. The result groups
// attachments visually with the other neomd headers so the user can see them
// at a glance when (re-)opening the editor:
//
//	# [neomd: to: …]
//	# [neomd: subject: …]
//	# [attach] /path/file1.pdf
//	# [attach] /path/file2.pdf
//
//	(body)
//
// Both `# [attach] ` and `[attach] ` (the form used by the <leader>a yazi
// helper for inline placement, especially of images) are recognized by
// extractInlineAttachments on save. No-op for an empty list.
func injectAttachmentsIntoPrelude(prelude string, paths []string) string {
	if len(paths) == 0 {
		return prelude
	}
	idx := strings.Index(prelude, "\n\n")
	if idx < 0 {
		return prelude
	}
	var b strings.Builder
	for _, p := range paths {
		b.WriteString("# [attach] ")
		b.WriteString(p)
		b.WriteString("\n")
	}
	return prelude[:idx+1] + b.String() + prelude[idx+1:]
}

// filterValidAttachments returns paths pointing to existing regular files.
// Anything missing, a directory, or otherwise non-regular is split out into
// 'skipped' so the caller can surface it. Silently attaching such a path makes
// the SMTP send fail with "is a directory", or — worse — attach the wrong
// file's contents if the path happens to be readable. Seen in the wild when
// the yazi file picker (invoked via <leader>a in nvim or `a` in pre-send)
// returns the path under the cursor rather than the path the user intended.
func filterValidAttachments(paths []string) (valid, skipped []string) {
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			skipped = append(skipped, p)
			continue
		}
		valid = append(valid, p)
	}
	return
}

// readAttachLastDir returns the remembered attachment folder stored in
// stateFile, or "" if it is missing or no longer an existing directory.
func readAttachLastDir(stateFile string) string {
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
	if dir == "" {
		return ""
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// writeAttachLastDir remembers the folder of pickedFile in stateFile.
// Best-effort: a failed write only means the next picker opens elsewhere.
func writeAttachLastDir(stateFile, pickedFile string) {
	_ = os.WriteFile(stateFile, []byte(filepath.Dir(pickedFile)+"\n"), 0o600)
}

// extractInlineAttachments scans body for [attach] /path lines and removes
// them, returning the file paths separately. Two forms are recognized:
//   - "[attach] /path"   — used by the <leader>a yazi helper in neovim for
//     inline placement (e.g. image positioned next to a paragraph).
//   - "# [attach] /path" — used by injectAttachmentsIntoPrelude when
//     re-opening the editor; visually grouped with the other neomd headers.
//
// For each path:
//   - Image files (.png, .jpg, …) are converted to ![](path) markdown refs so
//     goldmark renders them as <img> tags inline; the sender embeds them via CID.
//   - Non-image files are returned as file attachment paths (appended at bottom).
//
// Returns (filePaths, cleanBody).
func extractInlineAttachments(body string) (files []string, clean string) {
	var kept []string
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		var rest string
		// Header form ("# [attach]") is what injectAttachmentsIntoPrelude
		// writes for existing m.attachments on re-edit/spell/AI/continueDraft;
		// it must round-trip back to a file attachment regardless of
		// extension, otherwise an image attachment silently becomes an inline
		// markdown image and disappears from m.attachments.
		var header bool
		switch {
		case strings.HasPrefix(trimmed, "# [attach] "):
			rest = strings.TrimSpace(trimmed[len("# [attach] "):])
			header = true
		case strings.HasPrefix(trimmed, "[attach] "):
			rest = strings.TrimSpace(trimmed[len("[attach] "):])
		default:
			kept = append(kept, line)
			continue
		}
		if rest == "" {
			continue
		}
		if !header && imageExts[strings.ToLower(filepath.Ext(rest))] {
			// Inline: replace with markdown image ref so position is preserved.
			// Images placed via <leader>a inline use plain "[attach] /img" and
			// render where the user put them. Angle-bracket destination
			// (CommonMark) lets goldmark parse paths containing spaces.
			kept = append(kept, "![](<"+rest+">)")
		} else {
			files = append(files, rest)
		}
	}
	return files, strings.Join(kept, "\n")
}

// extractHTMLSignatureMarker scans body for the [html-signature] marker or
// its short alias [sig] (own line, surrounding whitespace ignored).
// If found, removes it and returns (true, cleanBody).
// If not found, returns (false, body unchanged).
// markHTMLSignaturePosition is extractHTMLSignatureMarker for the send and
// preview paths: the first marker line outside fenced code is replaced by
// smtp.HTMLSignaturePlaceholder on its own paragraph instead of being dropped,
// so smtp.InjectHTMLSignature puts the HTML signature there (e.g. under the
// reply, above the quoted history) rather than at the very end. Other markers
// are dropped as before. Without a marker the body is returned unchanged.
// Listmonk bodies must keep using extractHTMLSignatureMarker.
func markHTMLSignaturePosition(body string) (includeHTMLSig bool, marked string) {
	var kept []string
	placed, inFence := false, false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
		if trimmed == "[html-signature]" || trimmed == "[sig]" {
			includeHTMLSig = true
			if !placed && !inFence {
				kept = append(kept, "", smtp.HTMLSignaturePlaceholder, "")
				placed = true
			}
			continue
		}
		kept = append(kept, line)
	}
	return includeHTMLSig, strings.Join(kept, "\n")
}

func extractHTMLSignatureMarker(body string) (includeHTMLSig bool, clean string) {
	var kept []string
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "[html-signature]" || trimmed == "[sig]" {
			includeHTMLSig = true
			continue
		}
		kept = append(kept, line)
	}
	return includeHTMLSig, strings.Join(kept, "\n")
}

// ── View ──────────────────────────────────────────────────────────────────

func (m Model) View() string {
	if m.width == 0 {
		return "Loading…"
	}
	switch m.state {
	case stateInbox:
		return m.viewInbox()
	case stateReading:
		return m.viewReader()
	case stateCompose:
		return m.viewCompose()
	case statePresend:
		return m.viewPresend()
	case stateHelp:
		return m.viewHelp()
	case stateWelcome:
		return m.viewWelcome()
	case stateReaction:
		return m.viewReaction()
	case stateContacts:
		return m.viewContacts()
	case stateTags:
		return m.viewTags()
	case stateNote:
		return m.viewNote()
	case stateKeywordTest:
		return m.viewKeywordTest()
	}
	return ""
}

func (m Model) viewPresend() string {
	ps := m.pendingSend
	if ps == nil {
		return ""
	}
	isListmonk := m.cfg.ListmonkEnabled() && listmonk.IsTriggerAddress(m.listmonkTriggers(), ps.to)
	var b strings.Builder
	if isListmonk {
		b.WriteString(styleHeader.Render("  Newsletter via Listmonk") + "\n")
		b.WriteString(styleSeparator.Render(strings.Repeat("─", m.width)) + "\n")
		triggers := m.listmonkTriggers()
		listIDs := listmonk.ResolveListIDs(triggers, ps.to)
		templateID := listmonk.ResolveTemplateID(triggers, ps.to)
		delay := m.cfg.Listmonk.DelayMinutes
		if delay == 0 {
			delay = 30
		}
		tmplPart := ""
		if templateID != 0 {
			tmplPart = fmt.Sprintf(" · Template: %d", templateID)
		}
		b.WriteString(styleHelp.Render(fmt.Sprintf("  Lists: %v%s · Schedule: in %d min", listIDs, tmplPart, delay)) + "\n\n")
	} else {
		b.WriteString(styleHeader.Render("  Ready to send") + "\n")
		b.WriteString(styleSeparator.Render(strings.Repeat("─", m.width)) + "\n\n")
	}

	v := m.validatePendingSend(ps)
	lbl := styleInputLabel.Render
	errLbl := styleError.Width(composeLabelWidth).Render

	if v.FromErr != "" {
		b.WriteString(errLbl("From:") + " " + styleError.Render(ps.invalidFrom+"  ⚠ "+v.FromErr) + "\n")
	} else {
		fromLine := m.presendFrom()
		if len(m.presendFroms()) > 1 {
			fromLine += styleHelp.Render("  (ctrl+f to cycle)")
		}
		b.WriteString(lbl("From:") + " " + fromLine + "\n")
	}

	if v.ToErr != "" {
		toVal := ps.to
		if strings.TrimSpace(toVal) == "" {
			toVal = "(empty)"
		}
		b.WriteString(errLbl("To:") + "  " + styleError.Render(toVal+"  ⚠ "+v.ToErr) + "\n")
	} else {
		b.WriteString(lbl("To:") + "  " + ps.to + "\n")
	}

	if v.CCErr != "" {
		b.WriteString(errLbl("Cc:") + "  " + styleError.Render(ps.cc+"  ⚠ "+v.CCErr) + "\n")
	} else if ps.cc != "" {
		b.WriteString(lbl("Cc:") + "  " + ps.cc + "\n")
	}

	if v.BCCErr != "" {
		b.WriteString(errLbl("Bcc:") + " " + styleError.Render(ps.bcc+"  ⚠ "+v.BCCErr) + "\n")
	} else if ps.bcc != "" {
		b.WriteString(lbl("Bcc:") + " " + ps.bcc + "\n")
	}

	b.WriteString(lbl("Subject:") + " " + ps.subject + "\n")

	for _, herr := range v.HeaderErrs {
		b.WriteString(styleError.Render("  ⚠ Invalid header: "+herr) + "\n")
	}

	// Show first 3 non-empty lines of body as a preview (skip [attach] lines already extracted)
	preview := 0
	for _, line := range strings.Split(ps.body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		b.WriteString(styleHelp.Render("  > "+line) + "\n")
		preview++
		if preview >= 3 {
			break
		}
	}

	b.WriteString("\n")
	if len(m.attachments) > 0 {
		for _, a := range m.attachments {
			b.WriteString("  [attach] " + filepath.Base(a) + "\n")
		}
		b.WriteString("\n")
	}
	sendKey := m.sendKey()
	presendHints := func() string {
		if v.HasErrors() {
			return styleHelp.Render("  e edit · ctrl+b cc/bcc · ctrl+f from · d draft · esc cancel · x discard")
		}
		if isListmonk {
			return styleHelp.Render(fmt.Sprintf("  %s schedule campaign · e edit · p preview · ctrl+f from · d draft · esc cancel · x discard", sendKey))
		}
		aiHint := ""
		if strings.TrimSpace(m.cfg.AI.Command) != "" {
			aiHint = " · i AI (quit to return)"
		}
		if m.isError && m.status != "" {
			return styleHelp.Render(fmt.Sprintf("  e edit · ctrl+b cc/bcc · d draft · %s retry send · l later · esc cancel · x discard", sendKey))
		}
		return styleHelp.Render(fmt.Sprintf("  %s send · l later · e edit · s spell · p preview · a attach · D remove attach%s · ctrl+f from · ctrl+b cc/bcc · d draft · esc cancel · x discard", sendKey, aiHint))
	}
	if m.sending {
		label := m.sendingLabel
		if label == "" {
			label = "Sending…"
		}
		b.WriteString(fmt.Sprintf("  %s %s", m.spinner.View(), label))
	} else if m.aiPromptActive {
		// One-line instruction prompt active — replaces the help footer
		// until the user submits (Enter) or cancels (Esc).
		b.WriteString(styleInputLabel.Render("AI prompt:") + " " + m.aiPromptInput.View())
	} else if m.sendLaterActive {
		b.WriteString(styleInputLabel.Render("Send at:") + " " + m.sendLaterInput.View() +
			styleHelp.Render("  · enter schedule · esc cancel"))
	} else if m.pendingDiscard {
		b.WriteString(statusBar(m.status, m.isError))
	} else if m.status != "" {
		b.WriteString(formatPresendStatus(m.status, m.isError, m.width) + "\n\n" + presendHints())
	} else if v.HasErrors() {
		b.WriteString(formatPresendStatus("Cannot send: fix header error(s) above", true, m.width) + "\n\n" + presendHints())
	} else {
		b.WriteString(presendHints())
	}
	return b.String()
}

func (m Model) viewInbox() string {
	var b strings.Builder

	// Account indicator (only shown when more than one account configured)
	activeTab := m.folders[m.activeFolderI]
	if m.offTabFolder != "" {
		activeTab = "" // deselect all tabs; off-tab folder shown separately
	}
	header, _ := folderTabs(m.folders, activeTab, m.folderCounts)
	if m.offTabFolder != "" {
		header += styleSeparator.Render(" │ ") + styleHeader.Render(m.offTabFolder)
	}
	if len(m.accounts) > 1 {
		acct := styleDate.Render("  " + m.activeAccount().Name + " ·")
		header = acct + "  " + header
	}
	if len(m.markedUIDs) > 0 {
		header += styleDate.Render(fmt.Sprintf("  [%d marked · esc to clear]", len(m.markedUIDs)))
	}
	if m.refreshing {
		header += styleDate.Render(" ↻")
	}
	b.WriteString(header + "\n")
	b.WriteString(styleSeparator.Render(strings.Repeat("─", m.width)) + "\n")

	if m.loading {
		loadingText := "Loading…"
		if bp := m.bulkProgress; bp != nil && bp.total > 0 {
			loadingText = bp.String()
		}
		b.WriteString(fmt.Sprintf("  %s %s\n", m.spinner.View(), loadingText))
	} else if len(m.emails) == 0 {
		b.WriteString(styleStatus.Render("  No messages.") + "\n")
	} else {
		b.WriteString(m.inbox.View())
	}

	b.WriteString("\n")
	if m.cmdMode {
		b.WriteString(viewCmdLine(m.cmdText, m.width))
	} else if bp := m.bulkProgress; bp != nil && !m.loading {
		b.WriteString(statusBar(bp.String(), false))
	} else if m.imapSearchActive || m.imapSearchResults {
		b.WriteString(m.viewIMAPSearchBar())
	} else if m.filterActive || m.filterText != "" {
		cursor := ""
		if m.filterActive {
			cursor = "█"
		}
		b.WriteString(styleHelp.Render(fmt.Sprintf("  / %s%s  · enter confirm · esc clear", m.filterText, cursor)))
	} else if m.status != "" {
		b.WriteString(statusBar(m.status, m.isError))
	} else if len(m.tags.active) > 0 {
		b.WriteString(styleHelp.Render("  " + m.tags.tagFilterLabel() + "  · <space>t f/F change · esc clear"))
	} else {
		b.WriteString(m.inboxHintBar())
	}
	return b.String()
}

// inboxHintBar is the bottom help line of the inbox view. It starts with a
// "↓ more below" cue while the folder may hold more than the loaded rows
// (load-more on j/d at the last row) — at the front because the terminal
// clips the line, so a tail cue would never be seen — and ends with the
// account switch hint and "│ N loaded".
func (m Model) inboxHintBar() string {
	help := inboxHelp(m.folders[m.activeFolderI], m.moreBelow())
	if len(m.accounts) > 1 {
		help += styleHelp.Render(" · ctrl+a switch account")
	}
	if len(m.emails) > 0 {
		help += styleDate.Render(fmt.Sprintf("  │  %d loaded", len(m.emails)))
	}
	return help
}

// moreBelow reports whether the visible folder may hold more messages than
// the loaded rows: inbox_count > 0, a tab folder, and no load (initial or
// load-more) has yet returned fewer rows than requested (folderComplete).
func (m Model) moreBelow() bool {
	if len(m.emails) == 0 || m.cfg == nil || m.cfg.UI.InboxCount <= 0 || m.inSyntheticView() {
		return false
	}
	return !m.folderComplete[cacheKey(m.activeAccountName(), m.activeFolder())]
}

func (m Model) viewReader() string {
	var b strings.Builder
	b.WriteString(styleHeader.Render("  ← q") + "  " + styleStatus.Render(m.folders[m.activeFolderI]) + "\n")
	if m.loading {
		b.WriteString(fmt.Sprintf("  %s Loading…\n", m.spinner.View()))
	} else {
		b.WriteString(m.reader.View())
	}
	isDraft := m.openEmail != nil && m.openEmail.Folder == m.cfg.Folders.Drafts
	if m.status != "" {
		b.WriteString("\n" + statusBar(m.status, m.isError))
	} else {
		b.WriteString("\n" + readerHelp(isDraft, len(m.openLinks) > 0))
	}
	return b.String()
}

func (m Model) viewCompose() string {
	var b strings.Builder
	b.WriteString(styleHeader.Render("  New Message") + "\n")
	b.WriteString(styleSeparator.Render(strings.Repeat("─", m.width)) + "\n\n")

	// From line — always shown so you know who you're sending as.
	lbl := styleInputLabel.Render
	fromLine := m.presendFrom()
	if len(m.presendFroms()) > 1 {
		fromLine += styleHelp.Render("  (ctrl+f to cycle)")
	}
	b.WriteString(lbl("From:") + " " + fromLine + "\n")

	b.WriteString(m.compose.view() + "\n\n")
	if len(m.attachments) > 0 {
		for _, a := range m.attachments {
			b.WriteString("  [attach] " + filepath.Base(a) + "\n")
		}
		b.WriteString("\n")
	}
	if m.status != "" {
		b.WriteString(statusBar(m.status, m.isError))
	} else {
		b.WriteString(composeHelp(int(m.compose.step), len(m.presendFroms()) > 1))
	}
	return b.String()
}

func (m Model) updateReaction(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q":
		m.state = m.prevState
		m.reactionEmail = nil
		return m, nil

	case "j", "down":
		if m.reactionSelected < len(defaultReactions)-1 {
			m.reactionSelected++
		}

	case "k", "up":
		if m.reactionSelected > 0 {
			m.reactionSelected--
		}

	case "1", "2", "3", "4", "5", "6", "7", "8":
		idx, _ := strconv.Atoi(msg.String())
		if idx >= 1 && idx <= len(defaultReactions) {
			return m.sendReaction(idx - 1)
		}

	case "enter":
		return m.sendReaction(m.reactionSelected)
	}

	return m, nil
}

func (m Model) updateHelp(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.helpSearchActive {
			if m.helpSearch != "" {
				m.helpSearch = ""
				m.helpScroll = 0
			} else {
				m.helpSearchActive = false
			}
		} else if m.helpSearch != "" {
			m.helpSearch = ""
			m.helpScroll = 0
		} else {
			m.state = m.prevState
		}
	case "enter":
		if m.helpSearchActive {
			m.helpSearchActive = false
		}
	case "q":
		if !m.helpSearchActive {
			m.state = m.prevState
		} else {
			m.helpSearch += "q"
		}
	case "backspace", "ctrl+h":
		if m.helpSearchActive && len(m.helpSearch) > 0 {
			runes := []rune(m.helpSearch)
			m.helpSearch = string(runes[:len(runes)-1])
			m.helpScroll = 0
		}
	case "/":
		if m.helpSearchActive {
			m.helpSearch += "/"
			m.helpScroll = 0
		} else {
			m.helpSearchActive = true
		}
	case "j", "down":
		if m.helpSearchActive {
			m.helpSearch += "j"
			m.helpScroll = 0
		} else {
			m.helpScroll++
		}
	case "k", "up":
		if m.helpSearchActive {
			m.helpSearch += "k"
			m.helpScroll = 0
		} else if m.helpScroll > 0 {
			m.helpScroll--
		}
	case "d":
		if m.helpSearchActive {
			m.helpSearch += "d"
			m.helpScroll = 0
		} else {
			m.helpScroll += m.helpPageSize()
		}
	case "ctrl+d":
		if !m.helpSearchActive {
			m.helpScroll += m.helpPageSize()
		}
	case "u":
		if m.helpSearchActive {
			m.helpSearch += "u"
			m.helpScroll = 0
		} else {
			m.helpScroll -= m.helpPageSize()
		}
	case "ctrl+u":
		if !m.helpSearchActive {
			m.helpScroll -= m.helpPageSize()
		}
	default:
		if m.helpSearchActive && len(msg.String()) == 1 {
			m.helpSearch += msg.String()
			m.helpScroll = 0
		}
	}
	m.clampHelpScroll()
	return m, nil
}

func (m Model) viewHelp() string {
	keyStyle := lipgloss.NewStyle().Foreground(colorPrimary).Bold(true).Width(24)
	titleStyle := lipgloss.NewStyle().Foreground(colorDateCol).Bold(true)
	descStyle := lipgloss.NewStyle().Foreground(colorText)
	matchStyle := lipgloss.NewStyle().Foreground(colorAuthorUnread).Bold(true)

	filter := strings.ToLower(m.helpSearch)

	// Build header with logo on the right (only if at top of scroll)
	var headerLines []string
	if m.helpScroll == 0 {
		heading := styleHeader.Render("  Keyboard shortcuts")
		logo := asciiLogoCompact(colorPrimary)
		logoLines := strings.Split(strings.TrimPrefix(logo, "\n"), "\n")

		// Shorten separator to fit left column only
		leftColWidth := 70
		sep := styleSeparator.Render(strings.Repeat("─", leftColWidth))

		// Create header rows with logo on the right
		leftStyle := lipgloss.NewStyle().Width(leftColWidth).Align(lipgloss.Left)

		// First line: heading + logo line 1
		headerLines = append(headerLines, lipgloss.JoinHorizontal(lipgloss.Top,
			leftStyle.Render(heading),
			logoLines[0]))

		// Second line: separator + logo line 2
		headerLines = append(headerLines, lipgloss.JoinHorizontal(lipgloss.Top,
			leftStyle.Render(sep),
			logoLines[1]))

		// Remaining logo lines with empty left side
		for i := 2; i < len(logoLines); i++ {
			headerLines = append(headerLines, lipgloss.JoinHorizontal(lipgloss.Top,
				leftStyle.Render(""),
				logoLines[i]))
		}
	} else {
		// When scrolled, just show normal header
		heading := styleHeader.Render("  Keyboard shortcuts")
		sep := styleSeparator.Render(strings.Repeat("─", m.width))
		headerLines = []string{heading, sep}
	}

	lines := headerLines
	for _, sec := range HelpSections {
		var matched [][2]string
		for _, row := range sec.Rows {
			if filter == "" || strings.Contains(strings.ToLower(row[0]), filter) || strings.Contains(strings.ToLower(row[1]), filter) {
				matched = append(matched, row)
			}
		}
		if len(matched) == 0 {
			continue
		}
		lines = append(lines, "", titleStyle.Render("  "+sec.Title))
		for _, row := range matched {
			lines = append(lines, "  "+keyStyle.Render(row[0])+descStyle.Render(row[1]))
		}
	}

	var searchLine string
	if m.helpSearchActive {
		searchLine = matchStyle.Render("  /"+m.helpSearch+"█") + styleHelp.Render("  · enter done · esc clear")
	} else if filter != "" {
		searchLine = matchStyle.Render("  /"+m.helpSearch) + styleHelp.Render("  · j/k scroll · / edit filter · esc clear")
	} else {
		searchLine = styleHelp.Render("  j/k scroll · d/u page · / filter · ? or q close")
	}

	contentHeight := m.height - 1
	if contentHeight < 1 {
		contentHeight = len(lines)
	}
	start := m.helpScroll
	if start < 0 {
		start = 0
	}
	maxStart := len(lines) - contentHeight
	if maxStart < 0 {
		maxStart = 0
	}
	if start > maxStart {
		start = maxStart
	}
	end := start + contentHeight
	if end > len(lines) {
		end = len(lines)
	}

	var b strings.Builder
	for _, line := range lines[start:end] {
		b.WriteString(line + "\n")
	}
	b.WriteString(searchLine)
	return b.String()
}

func (m Model) helpPageSize() int {
	if m.height <= 8 {
		return 1
	}
	return (m.height - 4) / 2
}

func (m Model) helpContentLineCount() int {
	filter := strings.ToLower(m.helpSearch)
	count := 2
	for _, sec := range HelpSections {
		matched := 0
		for _, row := range sec.Rows {
			if filter == "" || strings.Contains(strings.ToLower(row[0]), filter) || strings.Contains(strings.ToLower(row[1]), filter) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		count += 2 + matched
	}
	return count
}

func (m *Model) clampHelpScroll() {
	if m.helpScroll < 0 {
		m.helpScroll = 0
	}
	contentHeight := m.height - 1
	if contentHeight < 1 {
		contentHeight = 1
	}
	maxScroll := m.helpContentLineCount() - contentHeight
	if maxScroll < 0 {
		maxScroll = 0
	}
	if m.helpScroll > maxScroll {
		m.helpScroll = maxScroll
	}
}

// ── Helpers ───────────────────────────────────────────────────────────────

func splitAddr(addr string) (host, port string) {
	h, p, _ := strings.Cut(addr, ":")
	if p == "" {
		p = "587"
	}
	return h, p
}

// Ensure Model satisfies tea.Model.
var _ tea.Model = Model{}
