// Package imap provides a minimal IMAP client for neomd.
// Adapted from github.com/wesm/msgvault/internal/imap/client.go.
package imap

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	htmlmd "github.com/JohannesKaufmann/html-to-markdown"
	"github.com/PuerkitoBio/goquery"
	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset" // charset decoders for ISO-8859-1, Windows-1252, etc. (bodies via go-message, envelopes via envelopeWordDecoder)
	"github.com/emersion/go-message/mail"
	"github.com/sspaeti/neomd/internal/mailtls"
	"github.com/sspaeti/neomd/internal/oauth2"
	"github.com/sspaeti/neomd/internal/schedule"
)

// Email is a fully parsed email message.
// Attachment holds a decoded email attachment (file or inline binary part).
type Attachment struct {
	Filename         string // from Content-Disposition filename or Content-Type name param
	ContentType      string // e.g. "application/pdf"
	ContentID        string // Content-ID without angle brackets (for inline cid: references)
	Data             []byte // nil when the part was left on the server (see Part)
	IsCalendarInvite bool   // true for text/calendar parts or filenames ending in .ics
	Size             uint32 // transfer size from BODYSTRUCTURE (0 when unknown)
	Part             []int  // IMAP section path for FetchPart; set only by the lazy body fetch
}

type Email struct {
	UID           uint32
	From          string
	To            string
	CC            string // comma-separated CC addresses (may be empty)
	BCC           string // comma-separated BCC addresses (mainly useful for Drafts)
	ReplyTo       string // Reply-To address if present (may be empty)
	Subject       string
	Date          time.Time
	Seen          bool
	Answered      bool // \Answered flag — set when replied to from any client
	Flagged       bool // \Flagged — the send-later daemon uses it as a claim marker
	Folder        string
	Size          uint32    // RFC822 size in bytes
	HasAttachment bool      // true if BODYSTRUCTURE contains an attachment part
	MessageID     string    // Message-ID from envelope (for threading)
	InReplyTo     string    // first In-Reply-To message ID (for threading)
	References    string    // References header (space-separated Message-IDs for threading)
	SendAt        time.Time // parsed X-Neomd-Send-At — non-zero only for send-later queued messages
	// Keywords are the message's IMAP keywords (flags without the backslash
	// prefix — system flags \Seen etc. live in the bools above). Server-side
	// tags ride here at zero extra protocol cost: FLAGS arrive in every
	// FetchHeaders call already. Comparisons are case-insensitive (some
	// servers normalize the case); neomd writes lowercase.
	Keywords []string
	// BodyStructure is the BODYSTRUCTURE already fetched with the headers; it
	// lets FetchBodyOf skip attachments on large mail without another round trip.
	BodyStructure imap.BodyStructure `json:"-"`
}

// Config holds connection parameters.
type Config struct {
	Host        string // e.g. "imap.example.com"
	Port        string // e.g. "993" or "143"
	User        string
	Password    string
	TLS         bool                   // implicit TLS (port 993)
	STARTTLS    bool                   // STARTTLS upgrade (port 143)
	TLSCertFile string                 // optional PEM CA/cert for self-signed local bridges
	TokenSource func() (string, error) // The token is used instead of the password for OAuth2 Accounts
	// Folders names the roles whose mailbox spelling varies by provider; it lets
	// the client redirect a configured name onto the mailbox that declares the
	// role (folders.go). Empty means "no redirect, use names as configured".
	Folders FolderNames
}

// Client wraps an IMAP connection with reconnection management.
type Client struct {
	cfg    Config
	logger *slog.Logger

	mu              sync.Mutex
	conn            *imapclient.Client
	selectedMailbox string
	lastActivity    time.Time // tracks last successful operation for health checks
	// hierDelim is the server's mailbox hierarchy delimiter (notes.go), 0 =
	// unknown; hierDelimKnown avoids repeating the LIST probe.
	hierDelim      rune
	hierDelimKnown bool
	// folderAliases redirects configured folder names onto the mailboxes this
	// account really has (folders.go); folderNotes records roles that could not
	// be resolved. Guarded by folderMu: written by bindFolders during connect,
	// read by every folder-taking operation and by the UI's status line.
	folderMu      sync.RWMutex
	folderAliases map[string]string
	folderNotes   map[string]string
}

// New creates a new IMAP client (does not connect yet).
func New(cfg Config) *Client {
	return &Client{cfg: cfg, logger: slog.Default()}
}

// InferSecurity determines TLS/STARTTLS for an IMAP port: explicit
// starttls=true is honored; 993 = implicit TLS, 143 = STARTTLS; non-standard
// ports (e.g. Proton Mail Bridge) default to TLS for security.
func InferSecurity(port string, userSTARTTLS bool) (useTLS, useSTARTTLS bool) {
	if userSTARTTLS {
		return false, true
	}
	switch port {
	case "993":
		return true, false
	case "143":
		return false, true
	default:
		return true, false
	}
}

// auditPath is the file every server-side MOVE/EXPUNGE is appended to
// (set via SetAuditLogPath, normally ~/.cache/neomd/moves.log). It exists so a
// "mail vanished" report can be traced to the exact operation instead of
// reconstructed from UIDs. Empty = disabled.
var (
	auditMu   sync.Mutex
	auditPath string
)

// SetAuditLogPath enables (non-empty) or disables ("") the move audit log.
func SetAuditLogPath(p string) {
	auditMu.Lock()
	defer auditMu.Unlock()
	auditPath = p
}

// audit appends one timestamped line to the audit log; failures are ignored
// (the log must never block or fail a mail operation).
func audit(format string, args ...any) {
	auditMu.Lock()
	p := auditPath
	auditMu.Unlock()
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// envelopeWordDecoder decodes RFC 2047 encoded-words in ENVELOPE fields
// (From/To/Cc display names, Subject). go-imap falls back to Go's default
// mime.WordDecoder, which only knows UTF-8, ISO-8859-1 and US-ASCII — an
// Outlook sender's "=?Windows-1252?Q?...?=" name would then leak raw into the
// inbox, reader and reply screens. go-message's charset.Reader covers
// Windows-125x, ISO-8859-x, KOI8, Shift_JIS, GBK, etc.
var envelopeWordDecoder = &mime.WordDecoder{CharsetReader: charset.Reader}

// clientOptions builds the go-imap options every connection uses.
func clientOptions(tlsCfg *tls.Config) *imapclient.Options {
	return &imapclient.Options{TLSConfig: tlsCfg, WordDecoder: envelopeWordDecoder}
}

func (c *Client) addr() string {
	return c.cfg.Host + ":" + c.cfg.Port
}

// connect establishes and authenticates the connection. Caller must hold mu.
func (c *Client) connect(_ context.Context) error {
	if c.conn != nil {
		return nil
	}
	addr := c.addr()
	tlsCfg, err := mailtls.Config(c.cfg.Host, c.cfg.TLSCertFile)
	if err != nil {
		return err
	}
	opts := clientOptions(tlsCfg)
	var (
		conn *imapclient.Client
	)
	switch {
	case c.cfg.TLS:
		conn, err = imapclient.DialTLS(addr, opts)
	case c.cfg.STARTTLS:
		conn, err = imapclient.DialStartTLS(addr, opts)
	default:
		return fmt.Errorf("refusing unencrypted connection to %s — use port 993 (TLS) or 143 (STARTTLS)", addr)
	}
	if err != nil && mailtls.ShouldRetryInsecureLocalhost(c.cfg.Host, c.cfg.TLSCertFile, err) {
		c.logger.Warn("retrying IMAP TLS connection with localhost self-signed certificate fallback", "host", c.cfg.Host, "port", c.cfg.Port)
		opts = clientOptions(mailtls.InsecureLocalhostConfig(c.cfg.Host))
		switch {
		case c.cfg.TLS:
			conn, err = imapclient.DialTLS(addr, opts)
		case c.cfg.STARTTLS:
			conn, err = imapclient.DialStartTLS(addr, opts)
		}
	}
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}

	if err := c.authenticate(conn); err != nil {
		_ = conn.Close()
		return err
	}
	c.conn = conn
	c.selectedMailbox = ""
	// Learn which mailbox plays which role on this account before any folder is
	// touched (folders.go). One extra LIST per connection.
	c.bindFolders(conn)
	return nil
}

// Dedicated authenticate function. It manages authentication for both plain and OAuth2 if a TokenSource exists.
func (c *Client) authenticate(conn *imapclient.Client) error {
	if c.cfg.TokenSource == nil {
		if err := conn.Login(c.cfg.User, c.cfg.Password).Wait(); err != nil {
			return fmt.Errorf("IMAP login: %w", err)
		}
		return nil
	}

	token, err := c.cfg.TokenSource()
	if err != nil {
		return fmt.Errorf("get OAuth2 token: %w", err)
	}
	saslClient := oauth2.XOAuth2Client(c.cfg.User, token)
	if err := conn.Authenticate(saslClient); err != nil {
		return fmt.Errorf("IMAP XOAUTH2: %w", err)
	}
	return nil
}

func (c *Client) reconnect(ctx context.Context) error {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.selectedMailbox = ""
	return c.connect(ctx)
}

// withConn runs fn on the IMAP connection, reconnecting if needed.
// Does NOT retry on network errors — safe for mutating operations (APPEND, MOVE, STORE).
func (c *Client) withConn(ctx context.Context, fn func(*imapclient.Client) error) error {
	return c.withConnRetryable(ctx, fn, false)
}

// withConnRetry runs fn on the IMAP connection with one automatic retry on network error.
// Only safe for idempotent/read-only operations (FETCH, SEARCH, SELECT, NOOP).
func (c *Client) withConnRetry(ctx context.Context, fn func(*imapclient.Client) error) error {
	return c.withConnRetryable(ctx, fn, true)
}

func (c *Client) withConnRetryable(ctx context.Context, fn func(*imapclient.Client) error, retry bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cerr := ctxErr(ctx); cerr != nil {
		return cerr // expired while waiting for the lock: leave the healthy conn alone
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	// After 2+ minutes of inactivity (e.g. laptop suspend/resume),
	// probe the connection with NOOP before running the real operation.
	if !c.lastActivity.IsZero() && time.Since(c.lastActivity) > 2*time.Minute {
		stopNoop := closeOnDone(ctx, c.conn)
		err := c.conn.Noop().Wait()
		stopNoop()
		if cerr := ctxErr(ctx); cerr != nil {
			_ = c.conn.Close()
			c.conn = nil
			c.selectedMailbox = ""
			return cerr
		}
		if err != nil {
			_ = c.conn.Close()
			c.conn = nil
			c.selectedMailbox = ""
			if err := c.connect(ctx); err != nil {
				return err
			}
		}
	}
	stop := closeOnDone(ctx, c.conn)
	err := fn(c.conn)
	stop()
	if err != nil {
		if cerr := ctxErr(ctx); cerr != nil {
			// The deadline closed the socket under fn: drop the dead
			// connection and report the timeout, never retry.
			_ = c.conn.Close()
			c.conn = nil
			c.selectedMailbox = ""
			return cerr
		}
		if isNetErr(err) {
			_ = c.conn.Close()
			c.conn = nil
			c.selectedMailbox = ""
			if retry {
				time.Sleep(1 * time.Second)
				if err := c.connect(ctx); err != nil {
					return err
				}
				if err := fn(c.conn); err != nil {
					if isNetErr(err) {
						_ = c.conn.Close()
						c.conn = nil
						c.selectedMailbox = ""
					}
					return err
				}
				c.lastActivity = time.Now()
				return nil
			}
		}
		return err
	}
	c.lastActivity = time.Now()
	return nil
}

// closeOnDone closes conn if ctx ends before the returned stop is called.
// go-imap v2's Wait() takes no context, so closing the socket is the only
// way to unblock a command stuck on a hung server or dead connection.
func closeOnDone(ctx context.Context, conn *imapclient.Client) (stop func()) {
	if ctx == nil || ctx.Done() == nil {
		return func() {}
	}
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopped:
		}
	}()
	return func() { close(stopped) }
}

// ctxErr is ctx.Err() tolerating the nil ctx many callers pass.
func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (c *Client) selectMailbox(mailbox string) error {
	mailbox = c.mailboxFor(mailbox)
	if c.selectedMailbox == mailbox {
		return nil
	}
	if _, err := c.conn.Select(mailbox, nil).Wait(); err != nil {
		c.selectedMailbox = "" // a failed SELECT leaves no mailbox selected (RFC 9051 §6.3.2)
		return fmt.Errorf("SELECT %q: %w", mailbox, err)
	}
	c.selectedMailbox = mailbox
	return nil
}

// beginSelect sends SELECT without waiting when folder is not the cached
// selection, so the caller can pipeline its first command behind it (RFC
// 9051 §5.5). Returns nil when no SELECT was needed.
func (c *Client) beginSelect(conn *imapclient.Client, folder string) *imapclient.SelectCommand {
	folder = c.mailboxFor(folder)
	if c.selectedMailbox == folder {
		return nil
	}
	return conn.Select(folder, nil)
}

// endSelect waits for a beginSelect command and records the selection only
// on success. The caller must still Wait() its pipelined command afterwards
// (to drain its response) even when this returns an error.
func (c *Client) endSelect(cmd *imapclient.SelectCommand, folder string) error {
	if cmd == nil {
		return nil
	}
	// mailboxFor is idempotent, so this records the same spelling beginSelect
	// used — otherwise the cache would hold a name no SELECT ever targeted.
	folder = c.mailboxFor(folder)
	if _, err := cmd.Wait(); err != nil {
		c.selectedMailbox = ""
		return fmt.Errorf("SELECT %q: %w", folder, err)
	}
	c.selectedMailbox = folder
	return nil
}

// Close logs out and closes the IMAP connection.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		_ = c.conn.Logout().Wait()
		_ = c.conn.Close()
		c.conn = nil
	}
}

// ResetMailboxSelection clears the cached selected mailbox, forcing the next
// FetchHeaders or similar operation to re-SELECT the mailbox and fetch fresh state.
// This is useful when refreshing to ensure new messages are visible.
func (c *Client) ResetMailboxSelection() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.selectedMailbox = ""
}

// TokenSource returns the OAuth2 token source for this client, or nil for
// password-authenticated accounts.
func (c *Client) TokenSource() func() (string, error) { return c.cfg.TokenSource }

// Addr returns the IMAP server address (host:port).
func (c *Client) Addr() string { return c.addr() }

// User returns the IMAP username.
func (c *Client) User() string { return c.cfg.User }

// ConfigCopy returns the connection config so a second client (background
// connection) can be built with identical credentials and TokenSource.
func (c *Client) ConfigCopy() Config { return c.cfg }

// Ping tests the IMAP connection by issuing a NOOP command.
func (c *Client) Ping(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		return conn.Noop().Wait()
	})
}

// FetchHeaders fetches the latest n message summaries from folder.
// sendAtHeaderSection requests only the X-Neomd-Send-At header field (peek,
// so \Seen is untouched) — it identifies send-later queued messages so the UI
// can mark them, without ever mutating the stored message.
func sendAtHeaderSection() []*imap.FetchItemBodySection {
	return []*imap.FetchItemBodySection{{
		Specifier:    imap.PartSpecifierHeader,
		HeaderFields: []string{schedule.HeaderSendAt},
		Peek:         true,
	}}
}

// parseSendAtSection extracts the RFC 3339 time from a fetched
// X-Neomd-Send-At header-fields section. Zero time when absent.
func parseSendAtSection(sections []imapclient.FetchBodySectionBuffer) time.Time {
	if len(sections) == 0 {
		return time.Time{}
	}
	for _, line := range strings.Split(string(sections[0].Bytes), "\r\n") {
		if i := strings.IndexByte(line, ':'); i > 0 && strings.EqualFold(strings.TrimSpace(line[:i]), schedule.HeaderSendAt) {
			if at, err := time.Parse(time.RFC3339, strings.TrimSpace(line[i+1:])); err == nil {
				return at
			}
		}
	}
	return time.Time{}
}

func (c *Client) FetchHeaders(ctx context.Context, folder string, n int) ([]Email, error) {
	defer trace(time.Now(), "FetchHeaders %s n=%d", folder, n)
	return c.fetchHeadersWindow(ctx, folder, n, nil)
}

// FetchMoreHeaders is the "load more" page: the n most recently received
// messages of folder whose UIDs are not in loaded, newest first. Empty when
// every message is loaded. n must be > 0.
func (c *Client) FetchMoreHeaders(ctx context.Context, folder string, n int, loaded map[uint32]bool) ([]Email, error) {
	defer trace(time.Now(), "FetchMoreHeaders %s n=%d loaded=%d", folder, n, len(loaded))
	if n <= 0 {
		return nil, nil
	}
	return c.fetchHeadersWindow(ctx, folder, n, loaded)
}

// fetchHeadersWindow fetches headers of the n most recently received messages
// of folder (all when n == 0), skipping UIDs in exclude, newest first.
func (c *Client) fetchHeadersWindow(ctx context.Context, folder string, n int, exclude map[uint32]bool) ([]Email, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var emails []Email
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		emails = nil // reset on retry to avoid duplicates
		sel := c.beginSelect(conn, folder)
		srch := conn.UIDSearch(&imap.SearchCriteria{}, nil)
		if err := c.endSelect(sel, folder); err != nil {
			_, _ = srch.Wait() // drain the pipelined response
			return err
		}
		searchData, err := srch.Wait()
		if err != nil {
			return fmt.Errorf("UID SEARCH: %w", err)
		}

		uidSet, ok := searchData.All.(imap.UIDSet)
		if !ok {
			return nil
		}
		allUIDs, _ := uidSet.Nums()
		if len(exclude) > 0 {
			kept := allUIDs[:0]
			for _, u := range allUIDs {
				if !exclude[uint32(u)] {
					kept = append(kept, u)
				}
			}
			allUIDs = kept
		}
		if len(allUIDs) == 0 {
			return nil
		}

		// Window: the n most recently received messages, newest first.
		// n=0 means no limit — fetch all (UID-descending, no extra round trip).
		sort.Slice(allUIDs, func(i, j int) bool { return allUIDs[i] < allUIDs[j] })
		if n > 0 && len(allUIDs) > n {
			allUIDs, err = newestUIDsByInternalDate(conn, allUIDs, n)
			if err != nil {
				return err
			}
		} else {
			for i, j := 0, len(allUIDs)-1; i < j; i, j = i+1, j-1 {
				allUIDs[i], allUIDs[j] = allUIDs[j], allUIDs[i]
			}
		}

		var fetchSet imap.UIDSet
		for _, uid := range allUIDs {
			fetchSet.AddNum(uid)
		}

		msgs, err := conn.Fetch(fetchSet, &imap.FetchOptions{
			UID:           true,
			Flags:         true,
			Envelope:      true,
			RFC822Size:    true,
			BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
			BodySection:   sendAtHeaderSection(),
		}).Collect()
		if err != nil {
			return fmt.Errorf("FETCH headers: %w", err)
		}

		byUID := make(map[imap.UID]*imapclient.FetchMessageBuffer, len(msgs))
		for _, m := range msgs {
			byUID[m.UID] = m
		}

		for _, uid := range allUIDs {
			m, ok := byUID[uid]
			if !ok {
				continue
			}
			e := Email{UID: uint32(m.UID), Folder: folder, SendAt: parseSendAtSection(m.BodySection)}
			for _, f := range m.Flags {
				if f == imap.FlagSeen {
					e.Seen = true
				}
				if f == imap.FlagAnswered {
					e.Answered = true
				}
				if f == imap.FlagFlagged {
					e.Flagged = true
				}
				if !strings.HasPrefix(string(f), "\\") {
					e.Keywords = append(e.Keywords, string(f))
				}
			}
			sort.Strings(e.Keywords) // server flag order is map-random; be deterministic
			if m.Envelope != nil {
				e.Subject = m.Envelope.Subject
				e.Date = m.Envelope.Date
				if len(m.Envelope.From) > 0 {
					a := m.Envelope.From[0]
					if a.Name != "" {
						e.From = a.Name + " <" + a.Addr() + ">"
					} else {
						e.From = a.Addr()
					}
				}
				if len(m.Envelope.To) > 0 {
					to := make([]string, 0, len(m.Envelope.To))
					for _, a := range m.Envelope.To {
						to = append(to, formatEnvelopeAddr(a))
					}
					e.To = strings.Join(to, ", ")
				}
				if len(m.Envelope.Cc) > 0 {
					cc := make([]string, 0, len(m.Envelope.Cc))
					for _, a := range m.Envelope.Cc {
						cc = append(cc, formatEnvelopeAddr(a))
					}
					e.CC = strings.Join(cc, ", ")
				}
				if len(m.Envelope.Bcc) > 0 {
					bcc := make([]string, 0, len(m.Envelope.Bcc))
					for _, a := range m.Envelope.Bcc {
						bcc = append(bcc, formatEnvelopeAddr(a))
					}
					e.BCC = strings.Join(bcc, ", ")
				}
				if len(m.Envelope.ReplyTo) > 0 {
					e.ReplyTo = m.Envelope.ReplyTo[0].Addr()
				}
				e.MessageID = m.Envelope.MessageID
				if len(m.Envelope.InReplyTo) > 0 {
					e.InReplyTo = m.Envelope.InReplyTo[0]
				}
				// Note: References header is fetched when the body is loaded (FetchBody)
				// because it's not available in the IMAP Envelope structure.
			}
			e.Size = uint32(m.RFC822Size)
			e.HasAttachment = hasAttachment(m.BodyStructure)
			e.BodyStructure = m.BodyStructure
			emails = append(emails, e)
		}
		return nil
	})
	return emails, err
}

// newestUIDsByInternalDate narrows uids (in the selected mailbox) to the n most
// recently received, newest first, by INTERNALDATE (ties broken by UID).
//
// "Highest n UIDs" is not "newest n": MOVE/COPY give a message a fresh,
// highest UID in the destination mailbox (RFC 9051 per-mailbox UIDs), so mail
// bulk-moved back into a folder — screener approve, `:reset-toscreen`, undo —
// fills a UID-selected window and pushes recent mail below the cutoff
// (issue #34). INTERNALDATE survives MOVE/COPY on every server tested.
// One cheap FETCH (UID INTERNALDATE) for all uids; the SORT extension is not
// used because Infomaniak and others do not offer it.
func newestUIDsByInternalDate(conn *imapclient.Client, uids []imap.UID, n int) ([]imap.UID, error) {
	var set imap.UIDSet
	set.AddNum(uids...)
	msgs, err := conn.Fetch(set, &imap.FetchOptions{UID: true, InternalDate: true}).Collect()
	if err != nil {
		return nil, fmt.Errorf("FETCH INTERNALDATE: %w", err)
	}
	type arrival struct {
		uid imap.UID
		t   time.Time
	}
	arr := make([]arrival, 0, len(msgs))
	for _, m := range msgs {
		arr = append(arr, arrival{m.UID, m.InternalDate})
	}
	sort.Slice(arr, func(i, j int) bool {
		if !arr[i].t.Equal(arr[j].t) {
			return arr[i].t.After(arr[j].t)
		}
		return arr[i].uid > arr[j].uid
	})
	if len(arr) > n {
		arr = arr[:n]
	}
	out := make([]imap.UID, len(arr))
	for i, a := range arr {
		out[i] = a.uid
	}
	return out, nil
}

// SearchUIDs returns all UIDs in folder without fetching any headers.
// Very fast — a single IMAP UID SEARCH ALL command regardless of mailbox size.
func (c *Client) SearchUIDs(ctx context.Context, folder string) ([]uint32, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "SearchUIDs %s", folder)
	var uids []uint32
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		uids = nil // reset on retry
		sel := c.beginSelect(conn, folder)
		srch := conn.UIDSearch(&imap.SearchCriteria{}, nil)
		if err := c.endSelect(sel, folder); err != nil {
			_, _ = srch.Wait() // drain the pipelined response
			return err
		}
		searchData, err := srch.Wait()
		if err != nil {
			return fmt.Errorf("UID SEARCH: %w", err)
		}
		uidSet, ok := searchData.All.(imap.UIDSet)
		if !ok {
			return nil
		}
		nums, _ := uidSet.Nums()
		for _, u := range nums {
			uids = append(uids, uint32(u))
		}
		return nil
	})
	return uids, err
}

// FetchUnseenCounts returns the number of unseen messages for each folder using
// IMAP STATUS — fast and does not SELECT/open the mailbox.
// folders maps a display label (e.g. "Inbox") to an IMAP mailbox name.
// Missing or inaccessible mailboxes are skipped silently.
func (c *Client) FetchUnseenCounts(ctx context.Context, folders map[string]string) (map[string]int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "FetchUnseenCounts %d folders", len(folders))
	var counts map[string]int
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		counts = make(map[string]int, len(folders)) // reset on retry
		// Send every STATUS before waiting for any: one round trip instead of
		// one per folder. STATUS depends on nothing the client has to read first.
		type inflight struct {
			label string
			cmd   *imapclient.StatusCommand
		}
		cmds := make([]inflight, 0, len(folders))
		for label, mailbox := range folders {
			cmds = append(cmds, inflight{label, conn.Status(c.mailboxFor(mailbox), &imap.StatusOptions{NumUnseen: true})})
		}
		var netErr error
		for _, f := range cmds {
			data, err := f.cmd.Wait()
			if err != nil {
				if isNetErr(err) && netErr == nil {
					netErr = err // keep draining the rest, then let withConnRetry reconnect
				}
				continue // folder may not exist; skip
			}
			if data.NumUnseen != nil {
				counts[f.label] = int(*data.NumUnseen)
			}
		}
		return netErr
	})
	return counts, err
}

// hasAttachment reports whether a BODYSTRUCTURE tree contains at least one
// part with Content-Disposition: attachment. Extended bodystructure must have
// been requested (FetchItemBodyStructure{Extended: true}) for Disposition to
// be populated; returns false if bs is nil.
func hasAttachment(bs imap.BodyStructure) bool {
	if bs == nil {
		return false
	}
	switch v := bs.(type) {
	case *imap.BodyStructureSinglePart:
		d := v.Disposition() // method call; returns nil if Extended is nil
		if d != nil && strings.EqualFold(d.Value, "attachment") {
			return true
		}
		// Inline images (Content-Disposition: inline or missing) also count
		return strings.EqualFold(v.Type, "image")
	case *imap.BodyStructureMultiPart:
		for _, child := range v.Children {
			if hasAttachment(child) {
				return true
			}
		}
	}
	return false
}

// SearchMessages searches a folder using IMAP SEARCH and returns matching emails
// with headers fetched. The query is matched against From, Subject, and To headers.
// Supports prefixes: "from:x", "subject:x", "to:x". Plain text searches all three.
// Searches ALL messages on the server, not just loaded ones.
func (c *Client) SearchMessages(ctx context.Context, folder, query string) ([]Email, error) {
	if query == "" {
		return nil, nil
	}
	return c.searchFolder(ctx, folder, buildSearchCriteria(query))
}

// searchFolderCap bounds the headers fetched per folder by searchFolder.
var searchFolderCap = 100

// searchFolder runs UID SEARCH with criteria in folder and fetches the
// newest searchFolderCap matching headers.
func (c *Client) searchFolder(ctx context.Context, folder string, criteria *imap.SearchCriteria) ([]Email, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "searchFolder %s", folder)
	var uids []uint32
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		uids = nil // reset on retry
		sel := c.beginSelect(conn, folder)
		srch := conn.UIDSearch(criteria, nil)
		if err := c.endSelect(sel, folder); err != nil {
			_, _ = srch.Wait() // drain the pipelined response
			return err
		}
		searchData, err := srch.Wait()
		if err != nil {
			return fmt.Errorf("UID SEARCH: %w", err)
		}
		uidSet, ok := searchData.All.(imap.UIDSet)
		if !ok {
			return nil
		}
		nums, _ := uidSet.Nums()
		// Cap results per folder to avoid huge fetches: keep the most
		// recently received matches (INTERNALDATE, not highest UID).
		if len(nums) > searchFolderCap {
			nums, err = newestUIDsByInternalDate(conn, nums, searchFolderCap)
			if err != nil {
				return err
			}
		}
		for _, u := range nums {
			uids = append(uids, uint32(u))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(uids) == 0 {
		return nil, nil
	}

	return c.FetchHeadersByUID(ctx, folder, uids)
}

// SearchAllFolders searches across multiple folders and returns combined results.
// Each folder is SELECTed and searched individually (IMAP limitation).
func (c *Client) SearchAllFolders(ctx context.Context, folders []string, query string) ([]Email, error) {
	if query == "" {
		return nil, nil
	}
	var all []Email
	for _, folder := range folders {
		emails, err := c.SearchMessages(ctx, folder, query)
		if cerr := ctxErr(ctx); cerr != nil {
			return all, cerr
		}
		if err != nil {
			// Skip folders that fail (e.g. don't exist on this server)
			continue
		}
		all = append(all, emails...)
	}
	return all, nil
}

// SearchByMessageIDs returns, across folders, every message whose
// Message-ID is one of ids OR whose In-Reply-To points at one of ids —
// the members of a user-merged thread plus direct replies to them.
// Folders that fail to SELECT are skipped, like SearchAllFolders.
func (c *Client) SearchByMessageIDs(ctx context.Context, folders []string, ids []string) ([]Email, error) {
	criteria := messageIDCriteria(ids)
	if criteria == nil {
		return nil, nil
	}
	var all []Email
	for _, folder := range folders {
		emails, err := c.searchFolder(ctx, folder, criteria)
		if err != nil {
			continue
		}
		all = append(all, emails...)
	}
	return all, nil
}

// messageIDCriteria builds OR(HEADER Message-ID id, HEADER In-Reply-To id, …)
// for every id. Angle brackets are stripped: HEADER is a substring match and
// servers differ on whether they index the brackets.
func messageIDCriteria(ids []string) *imap.SearchCriteria {
	var parts []imap.SearchCriteria
	for _, id := range ids {
		id = strings.Trim(strings.TrimSpace(id), "<>")
		if id == "" {
			continue
		}
		parts = append(parts,
			imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: id}}},
			imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "In-Reply-To", Value: id}}},
		)
	}
	return orCriteria(parts)
}

// orCriteria folds cs into a right-nested OR tree (go-imap only has binary OR).
func orCriteria(cs []imap.SearchCriteria) *imap.SearchCriteria {
	switch len(cs) {
	case 0:
		return nil
	case 1:
		c := cs[0]
		return &c
	}
	rest := orCriteria(cs[1:])
	return &imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{cs[0], *rest}}}
}

// FetchConversation searches across folders for emails related to the given
// subject, filtered by participant overlap. Used for the conversation/thread view.
// The subject should be the normalized base subject (Re:/Fwd: stripped).
// Participants is a set of email addresses involved in the conversation.
func (c *Client) FetchConversation(ctx context.Context, folders []string, subject string, participants map[string]bool) ([]Email, error) {
	if subject == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var all []Email
	for _, folder := range folders {
		emails, err := c.SearchMessages(ctx, folder, "subject:"+subject)
		if err != nil {
			continue
		}
		all = append(all, emails...)
	}
	// Filter: keep only emails where at least one participant matches.
	if len(participants) > 0 {
		var filtered []Email
		for _, e := range all {
			if participantMatch(e, participants) {
				filtered = append(filtered, e)
			}
		}
		all = filtered
	}
	return all, nil
}

// participantMatch returns true if any address in the email's From/To/CC
// is in the participants set.
func participantMatch(e Email, participants map[string]bool) bool {
	for _, addr := range append(SplitAddrs(e.From), append(SplitAddrs(e.To), SplitAddrs(e.CC)...)...) {
		if participants[strings.ToLower(addr)] {
			return true
		}
	}
	return false
}

// formatEnvelopeAddr renders an envelope address as "Name <addr>" when a
// display name is present, falling back to the bare address. Names containing
// characters that would break naive comma-splitting of the joined field
// (",", "<", ">", `"`) are dropped so SplitAddrs and RCPT extraction stay safe.
func formatEnvelopeAddr(a imap.Address) string {
	addr := a.Addr()
	name := strings.TrimSpace(a.Name)
	if name == "" || name == addr || strings.ContainsAny(name, `,<>"`) {
		return addr
	}
	return name + " <" + addr + ">"
}

// SplitAddrs splits a comma-separated address field and extracts bare lowercase addresses.
func SplitAddrs(field string) []string {
	var out []string
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// Extract from "Name <addr>" or bare "addr"
		if i := strings.IndexByte(part, '<'); i >= 0 {
			if j := strings.IndexByte(part, '>'); j > i {
				part = part[i+1 : j]
			}
		}
		part = strings.TrimSpace(strings.ToLower(part))
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// buildSearchCriteria parses a query string into IMAP SearchCriteria.
// Supports prefixes: "from:value", "subject:value", "to:value".
// Plain text without a prefix searches OR(FROM, SUBJECT, TO).
func buildSearchCriteria(query string) *imap.SearchCriteria {
	q := strings.TrimSpace(query)
	lower := strings.ToLower(q)

	switch {
	case strings.HasPrefix(lower, "from:"):
		val := strings.TrimSpace(q[5:])
		return &imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "From", Value: val}},
		}
	case strings.HasPrefix(lower, "subject:"):
		val := strings.TrimSpace(q[8:])
		return &imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: val}},
		}
	case strings.HasPrefix(lower, "to:"):
		val := strings.TrimSpace(q[3:])
		return &imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "To", Value: val}},
		}
	default:
		// Plain text: OR(FROM q, OR(SUBJECT q, TO q))
		return &imap.SearchCriteria{
			Or: [][2]imap.SearchCriteria{
				{
					{Header: []imap.SearchCriteriaHeaderField{{Key: "From", Value: q}}},
					{Or: [][2]imap.SearchCriteria{
						{
							{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: q}}},
							{Header: []imap.SearchCriteriaHeaderField{{Key: "To", Value: q}}},
						},
					}},
				},
			},
		}
	}
}

// FetchLatest fetches the n most recently received emails from a folder,
// newest first — the same INTERNALDATE window as FetchHeaders (n must be > 0).
func (c *Client) FetchLatest(ctx context.Context, folder string, n int) ([]Email, error) {
	if n <= 0 {
		return nil, nil
	}
	return c.FetchHeaders(ctx, folder, n)
}

// FetchLatestAllFolders fetches the N most recent emails across all given folders,
// sorted by date descending. Takes a few per folder proportionally.
func (c *Client) FetchLatestAllFolders(ctx context.Context, folders []string, total int) ([]Email, error) {
	perFolder := total / len(folders)
	if perFolder < 5 {
		perFolder = 5
	}
	var all []Email
	for _, folder := range folders {
		emails, err := c.FetchLatest(ctx, folder, perFolder)
		if err != nil {
			continue // skip folders that fail
		}
		all = append(all, emails...)
	}
	// Sort by date descending and cap
	sort.Slice(all, func(i, j int) bool {
		return all[i].Date.After(all[j].Date)
	})
	if len(all) > total {
		all = all[:total]
	}
	return all, nil
}

// FetchHeadersByUID fetches envelope headers for a specific slice of UIDs.
// Callers should pass small batches (≤200) to avoid oversized IMAP requests.
func (c *Client) FetchHeadersByUID(ctx context.Context, folder string, uids []uint32) ([]Email, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "FetchHeadersByUID %s count=%d", folder, len(uids))
	if len(uids) == 0 {
		return nil, nil
	}
	var emails []Email
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		emails = nil // reset on retry
		sel := c.beginSelect(conn, folder)
		var fetchSet imap.UIDSet
		for _, uid := range uids {
			fetchSet.AddNum(imap.UID(uid))
		}
		fetchCmd := conn.Fetch(fetchSet, &imap.FetchOptions{
			UID:           true,
			Flags:         true,
			Envelope:      true,
			RFC822Size:    true,
			BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
			BodySection:   sendAtHeaderSection(),
		})
		if err := c.endSelect(sel, folder); err != nil {
			_, _ = fetchCmd.Collect()
			return err
		}
		msgs, err := fetchCmd.Collect()
		if err != nil {
			return fmt.Errorf("FETCH headers: %w", err)
		}
		for _, m := range msgs {
			e := Email{UID: uint32(m.UID), Folder: folder, SendAt: parseSendAtSection(m.BodySection)}
			for _, f := range m.Flags {
				if f == imap.FlagSeen {
					e.Seen = true
				}
				if f == imap.FlagAnswered {
					e.Answered = true
				}
				if f == imap.FlagFlagged {
					e.Flagged = true
				}
				if !strings.HasPrefix(string(f), "\\") {
					e.Keywords = append(e.Keywords, string(f))
				}
			}
			sort.Strings(e.Keywords) // server flag order is map-random; be deterministic
			if m.Envelope != nil {
				e.Subject = m.Envelope.Subject
				e.Date = m.Envelope.Date
				if len(m.Envelope.From) > 0 {
					a := m.Envelope.From[0]
					if a.Name != "" {
						e.From = a.Name + " <" + a.Addr() + ">"
					} else {
						e.From = a.Addr()
					}
				}
				if len(m.Envelope.To) > 0 {
					to := make([]string, 0, len(m.Envelope.To))
					for _, a := range m.Envelope.To {
						to = append(to, formatEnvelopeAddr(a))
					}
					e.To = strings.Join(to, ", ")
				}
				if len(m.Envelope.Cc) > 0 {
					cc := make([]string, 0, len(m.Envelope.Cc))
					for _, a := range m.Envelope.Cc {
						cc = append(cc, formatEnvelopeAddr(a))
					}
					e.CC = strings.Join(cc, ", ")
				}
				if len(m.Envelope.Bcc) > 0 {
					bcc := make([]string, 0, len(m.Envelope.Bcc))
					for _, a := range m.Envelope.Bcc {
						bcc = append(bcc, formatEnvelopeAddr(a))
					}
					e.BCC = strings.Join(bcc, ", ")
				}
			}
			e.Size = uint32(m.RFC822Size)
			e.HasAttachment = hasAttachment(m.BodyStructure)
			e.BodyStructure = m.BodyStructure
			emails = append(emails, e)
		}
		return nil
	})
	return emails, err
}

// FetchBody fetches the body of a single message.
// Returns (markdownBody, rawHTML, webURL, attachments, references, error).
func (c *Client) FetchBody(ctx context.Context, folder string, uid uint32) (string, string, string, []Attachment, string, SpyPixelInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "FetchBody %s uid=%d", folder, uid)
	var markdown, rawHTML, webURL, references string
	var attachments []Attachment
	var spyPixels SpyPixelInfo
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}

		var fetchSet imap.UIDSet
		fetchSet.AddNum(imap.UID(uid))

		msgs, err := conn.Fetch(fetchSet, &imap.FetchOptions{
			UID:         true,
			BodySection: []*imap.FetchItemBodySection{{Peek: true}},
		}).Collect()
		if err != nil {
			return fmt.Errorf("FETCH body uid=%d: %w", uid, err)
		}
		if len(msgs) == 0 {
			return fmt.Errorf("message uid=%d not found in %s", uid, folder)
		}

		if len(msgs[0].BodySection) > 0 {
			markdown, rawHTML, webURL, attachments, references, spyPixels = parseBody(msgs[0].BodySection[0].Bytes)
		}
		return nil
	})
	return markdown, rawHTML, webURL, attachments, references, spyPixels, err
}

// ScanSpyPixels fetches the body (with Peek) and returns only spy pixel info.
// Lighter than FetchBody — skips markdown conversion and attachment extraction.
func (c *Client) ScanSpyPixels(ctx context.Context, folder string, uid uint32) (SpyPixelInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var spy SpyPixelInfo
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}
		var fetchSet imap.UIDSet
		fetchSet.AddNum(imap.UID(uid))
		msgs, err := conn.Fetch(fetchSet, &imap.FetchOptions{
			UID:         true,
			BodySection: []*imap.FetchItemBodySection{{Peek: true}},
		}).Collect()
		if err != nil {
			return fmt.Errorf("FETCH spy-scan uid=%d: %w", uid, err)
		}
		if len(msgs) == 0 || len(msgs[0].BodySection) == 0 {
			return nil
		}
		// Extract only the HTML part for spy pixel detection.
		htmlText := extractHTMLPart(msgs[0].BodySection[0].Bytes)
		if htmlText != "" {
			spy = detectSpyPixels(htmlText)
		}
		return nil
	})
	return spy, err
}

// extractHTMLPart pulls just the text/html content from raw MIME bytes.
func extractHTMLPart(raw []byte) string {
	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return ""
	}
	mr := mail.NewReader(e)
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				break
			}
			if p == nil {
				continue
			}
		}
		if h, ok := p.Header.(*mail.InlineHeader); ok {
			ct, _, _ := h.ContentType()
			if ct == "text/html" {
				data, _ := io.ReadAll(p.Body)
				return string(data)
			}
		}
	}
	return ""
}

// FetchRaw fetches the full raw MIME source (EML) for a single message.
func (c *Client) FetchRaw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var raw []byte
	err := c.withConnRetry(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}

		var fetchSet imap.UIDSet
		fetchSet.AddNum(imap.UID(uid))

		msgs, err := conn.Fetch(fetchSet, &imap.FetchOptions{
			UID:         true,
			BodySection: []*imap.FetchItemBodySection{{Peek: true}},
		}).Collect()
		if err != nil {
			return fmt.Errorf("FETCH raw uid=%d: %w", uid, err)
		}
		if len(msgs) == 0 {
			return fmt.Errorf("message uid=%d not found in %s", uid, folder)
		}

		if len(msgs[0].BodySection) > 0 {
			raw = msgs[0].BodySection[0].Bytes
		}
		return nil
	})
	return raw, err
}

// MoveMessage moves uid from src to dst using the IMAP MOVE command (RFC 6851).
// Returns the UID assigned at the destination (may differ from src UID on some
// servers). Returns 0 as destUID if the server does not report UIDPLUS (undo then skips the move)
// COPYUID data. Callers that need the dest UID for undo should capture it.
func (c *Client) MoveMessage(ctx context.Context, src string, uid uint32, dst string) (destUID uint32, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "MoveMessage %s uid=%d -> %s", src, uid, dst)
	// destUID stays 0 unless the server reports the new UID (UIDPLUS COPYUID).
	// Guessing "same UID" would let undo move an unrelated message that happens
	// to carry that UID in the destination folder.
	err = c.withConn(ctx, func(conn *imapclient.Client) error {
		dst = c.mailboxFor(dst) // before any SELECT/CREATE on it
		if err := c.selectMailbox(src); err != nil {
			return err
		}
		var uidSet imap.UIDSet
		uidSet.AddNum(imap.UID(uid))
		data, moveErr := conn.Move(uidSet, dst).Wait()
		if moveErr != nil {
			var imapErr *imap.Error
			if errors.As(moveErr, &imapErr) && imapErr.Code == imap.ResponseCodeTryCreate {
				if cerr := conn.Create(dst, nil).Wait(); cerr != nil {
					return fmt.Errorf("CREATE %s: %w", dst, cerr)
				}
				_ = conn.Subscribe(dst).Wait()
				c.selectedMailbox = ""
				if err := c.selectMailbox(src); err != nil {
					return err
				}
				var err2 error
				data, err2 = conn.Move(uidSet, dst).Wait()
				if err2 != nil {
					return fmt.Errorf("MOVE %d → %s (after CREATE): %w", uid, dst, err2)
				}
			} else {
				return fmt.Errorf("MOVE %d → %s: %w", uid, dst, moveErr)
			}
		}
		// Extract destination UID from UIDPLUS COPYUID response when available.
		if data != nil && data.DestUIDs != nil {
			if us, ok := data.DestUIDs.(imap.UIDSet); ok {
				if nums, ok2 := us.Nums(); ok2 && len(nums) > 0 {
					destUID = uint32(nums[0])
				}
			}
		}
		// The source mailbox stays selected after MOVE (RFC 9051 §6.4.8); the
		// server's untagged EXPUNGE responses are consumed by go-imap and every
		// later operation is UID-addressed, so no re-SELECT is needed. Clearing
		// the cache here cost one extra round trip per MOVE.
		audit("MOVE %s uid=%d -> %s destUID=%d", src, uid, dst, destUID)
		return nil
	})
	if err != nil {
		audit("MOVE-FAILED %s uid=%d -> %s err=%v", src, uid, dst, err)
	}
	return destUID, err
}

// EnsureFolders creates and subscribes any folders in the list that do not
// yet exist on the server. Already-existing folders are silently skipped.
// Returns the names of folders that were actually created.
func (c *Client) EnsureFolders(ctx context.Context, folders []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var created []string
	err := c.withConn(ctx, func(conn *imapclient.Client) error {
		for _, folder := range folders {
			if folder == "" {
				continue
			}
			// Create under the mailbox this server actually uses for the role, so
			// `:create-folders` cannot leave a dummy "Корзина" next to a real
			// "Удаленные" (folders.go).
			folder = c.mailboxFor(folder)
			err := conn.Create(folder, nil).Wait()
			if err != nil {
				var imapErr *imap.Error
				if errors.As(err, &imapErr) && imapErr.Code == imap.ResponseCodeAlreadyExists {
					// Folder exists — still ensure it's subscribed
					_ = conn.Subscribe(folder).Wait()
					continue
				}
				return fmt.Errorf("CREATE %s: %w", folder, err)
			}
			_ = conn.Subscribe(folder).Wait()
			created = append(created, folder)
		}
		return nil
	})
	return created, err
}

// ExpungeAll permanently deletes every message in folder by marking all
// messages \Deleted then issuing UID EXPUNGE.
func (c *Client) ExpungeAll(ctx context.Context, folder string, uids []uint32) error {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "ExpungeAll %s count=%d", folder, len(uids))
	if len(uids) == 0 {
		return nil
	}
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}
		var uidSet imap.UIDSet
		for _, uid := range uids {
			uidSet.AddNum(imap.UID(uid))
		}
		// Mark all \Deleted (silent — no need to read the response)
		if err := conn.Store(uidSet, &imap.StoreFlags{
			Op:     imap.StoreFlagsAdd,
			Silent: true,
			Flags:  []imap.Flag{imap.FlagDeleted},
		}, nil).Close(); err != nil {
			return fmt.Errorf("STORE \\Deleted: %w", err)
		}
		// Expunge only the UIDs we just marked (safe for concurrent clients)
		if _, err := conn.UIDExpunge(uidSet).Collect(); err != nil {
			return fmt.Errorf("UID EXPUNGE: %w", err)
		}
		c.selectedMailbox = ""
		audit("EXPUNGE %s uids=%v", folder, uids)
		return nil
	})
}

// MarkSeen marks a message as \Seen.
func (c *Client) MarkSeen(ctx context.Context, folder string, uid uint32) error {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "MarkSeen %s uid=%d", folder, uid)
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}
		var uidSet imap.UIDSet
		uidSet.AddNum(imap.UID(uid))
		return conn.Store(uidSet, &imap.StoreFlags{
			Op:    imap.StoreFlagsAdd,
			Flags: []imap.Flag{imap.FlagSeen},
		}, nil).Close()
	})
}

// MarkUnseen removes the \Seen flag, marking a message as unread.
func (c *Client) MarkUnseen(ctx context.Context, folder string, uid uint32) error {
	if ctx == nil {
		ctx = context.Background()
	}
	defer trace(time.Now(), "MarkUnseen %s uid=%d", folder, uid)
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}
		var uidSet imap.UIDSet
		uidSet.AddNum(imap.UID(uid))
		return conn.Store(uidSet, &imap.StoreFlags{
			Op:    imap.StoreFlagsDel,
			Flags: []imap.Flag{imap.FlagSeen},
		}, nil).Close()
	})
}

// MarkAnswered adds the \Answered flag to a message (set after replying).
func (c *Client) MarkAnswered(ctx context.Context, folder string, uid uint32) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}
		var uidSet imap.UIDSet
		uidSet.AddNum(imap.UID(uid))
		return conn.Store(uidSet, &imap.StoreFlags{
			Op:    imap.StoreFlagsAdd,
			Flags: []imap.Flag{imap.FlagAnswered},
		}, nil).Close()
	})
}

// MarkFlagged adds the \Flagged flag. The send-later daemon sets it to claim
// a due queued message before SMTP delivery, so a crash mid-send can never
// deliver twice — a flagged message is skipped on later scans.
func (c *Client) MarkFlagged(ctx context.Context, folder string, uid uint32) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		if err := c.selectMailbox(folder); err != nil {
			return err
		}
		var uidSet imap.UIDSet
		uidSet.AddNum(imap.UID(uid))
		return conn.Store(uidSet, &imap.StoreFlags{
			Op:    imap.StoreFlagsAdd,
			Flags: []imap.Flag{imap.FlagFlagged},
		}, nil).Close()
	})
}

// SaveSent APPENDs a raw MIME message to the given folder with the \Seen flag.
// Call this after a successful SMTP send to keep a copy in the Sent mailbox.
func (c *Client) SaveSent(ctx context.Context, folder string, raw []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		opts := &imap.AppendOptions{
			Flags: []imap.Flag{imap.FlagSeen},
			Time:  time.Now(),
		}
		cmd := conn.Append(c.mailboxFor(folder), int64(len(raw)), opts)
		if _, err := cmd.Write(raw); err != nil {
			return fmt.Errorf("APPEND write: %w", err)
		}
		if err := cmd.Close(); err != nil {
			return fmt.Errorf("APPEND close: %w", err)
		}
		if _, err := cmd.Wait(); err != nil {
			return fmt.Errorf("APPEND wait: %w", err)
		}
		return nil
	})
}

// SaveDraft APPENDs a raw MIME message to the given folder with the \Draft flag.
// The folder must already exist (use EnsureFolders if needed).
func (c *Client) SaveDraft(ctx context.Context, folder string, raw []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.withConn(ctx, func(conn *imapclient.Client) error {
		opts := &imap.AppendOptions{
			Flags: []imap.Flag{imap.FlagDraft, imap.FlagSeen},
			Time:  time.Now(),
		}
		cmd := conn.Append(c.mailboxFor(folder), int64(len(raw)), opts)
		if _, err := cmd.Write(raw); err != nil {
			return fmt.Errorf("APPEND write: %w", err)
		}
		if err := cmd.Close(); err != nil {
			return fmt.Errorf("APPEND close: %w", err)
		}
		if _, err := cmd.Wait(); err != nil {
			return fmt.Errorf("APPEND wait: %w", err)
		}
		return nil
	})
}

// parseBody extracts the best available content from a raw MIME message.
// Returns (markdownBody, rawHTML, webURL).
//   - markdownBody: what the TUI renders (HTML→markdown or normalised plain text)
//   - rawHTML:      original HTML part verbatim (empty for plain-text emails)
//   - webURL:       "view online" URL extracted from List-Post header or plain-text
//     preamble (e.g. Substack's "View this post on the web at https://…")
//
// isCalendarPart returns true if a part is an iCalendar invite by either its
// MIME type (text/calendar with optional method=…) or filename suffix.
func isCalendarPart(contentType, filename string) bool {
	if strings.HasPrefix(strings.ToLower(contentType), "text/calendar") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(filename), ".ics")
}

func parseBody(raw []byte) (markdown, rawHTML, webURL string, attachments []Attachment, references string, spyPixels SpyPixelInfo) {
	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return string(raw), "", "", nil, "", SpyPixelInfo{}
	}

	// Check if this is a neomd-authored draft. Drafts use the X-Neomd-Draft header
	// to signal that the plain text body is already markdown and should not be
	// normalized (which adds trailing spaces and would mutate the draft on each save/load).
	isDraft := e.Header.Get("X-Neomd-Draft") == "true"

	// Extract References header for email threading
	references = e.Header.Get("References")

	// List-Post header contains the canonical article URL on most newsletters:
	//   List-Post: <https://newsletter.example.com/p/slug>
	if lp := e.Header.Get("List-Post"); lp != "" {
		lp = strings.TrimSpace(lp)
		if strings.HasPrefix(lp, "<") && strings.HasSuffix(lp, ">") {
			u := lp[1 : len(lp)-1]
			if strings.HasPrefix(u, "http") {
				webURL = u
			}
		}
	}

	mr := mail.NewReader(e)
	var plainText, htmlText string
	cidToName := make(map[string]string) // Content-ID → filename for inline images

	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				break
			}
			// Unknown charset/encoding — continue with raw bytes rather than failing
			if p == nil {
				continue
			}
		}

		var ct string
		switch h := p.Header.(type) {
		case *mail.InlineHeader:
			var params map[string]string
			ct, params, _ = h.ContentType()
			if ct != "text/plain" && ct != "text/html" {
				// Inline binary part (e.g. image/png) — treat as download
				filename := params["name"]
				if filename == "" {
					if parts := strings.SplitN(ct, "/", 2); len(parts) == 2 {
						filename = "attachment." + parts[1]
					} else {
						filename = "attachment.bin"
					}
				}
				// Map Content-ID → filename so we can inject alt text into the HTML
				cid := strings.Trim(h.Get("Content-ID"), "<>")
				if cid != "" {
					cidToName[cid] = filename
				}
				data, _ := io.ReadAll(p.Body)
				attachments = append(attachments, Attachment{
					Filename:         filename,
					ContentType:      ct,
					ContentID:        cid,
					Data:             data,
					IsCalendarInvite: isCalendarPart(ct, filename),
				})
				continue
			}
		case *mail.AttachmentHeader:
			ct, _, _ = h.ContentType()
			filename, _ := h.Filename()
			data, _ := io.ReadAll(p.Body)
			if filename != "" {
				attachments = append(attachments, Attachment{
					Filename:         filename,
					ContentType:      ct,
					Data:             data,
					IsCalendarInvite: isCalendarPart(ct, filename),
				})
			}
			continue
		}

		data, _ := io.ReadAll(p.Body)
		switch ct {
		case "text/plain":
			if plainText == "" {
				plainText = string(data)
			}
		case "text/html":
			if htmlText == "" {
				htmlText = string(data)
			}
		}
	}

	// Inject alt attributes for CID images so cleanMarkdown keeps them as
	// [Image: filename.png] placeholders instead of stripping them as empty.
	if htmlText != "" && len(cidToName) > 0 {
		htmlText = injectCIDAlt(htmlText, cidToName)
	}

	// If List-Post didn't give us a URL, try the plain-text preamble.
	// Substack and some others open with "View this post on the web at https://…"
	if webURL == "" && plainText != "" {
		webURL = extractPlainTextWebURL(plainText)
	}

	// Prefer HTML: newsletters and modern emails have rich HTML while the
	// text/plain part is typically a stripped dump with raw redirect URLs.
	// Fall back to plain text for plain-text-only emails (e.g. direct replies).
	if htmlText != "" {
		md, spy := htmlToMarkdown(htmlText)
		return md, htmlText, webURL, attachments, references, spy
	}
	if plainText != "" {
		// For neomd drafts, return the raw markdown without normalization.
		// Normalization adds trailing spaces for hard line breaks, which would
		// mutate the draft content on each save/reopen cycle.
		if isDraft {
			// Only the wire line endings are undone: BuildDraftMessage writes
			// CRLF, and a reopened draft mixed into the LF prelude would show
			// ^M on every body line in the editor and drift on each re-save.
			plainText = strings.ReplaceAll(plainText, "\r\n", "\n")
			plainText = strings.ReplaceAll(plainText, "\r", "\n")
			return plainText, "", webURL, attachments, references, SpyPixelInfo{}
		}
		return normalizePlainText(plainText), "", webURL, attachments, references, SpyPixelInfo{}
	}
	return "(no body)", "", webURL, attachments, references, SpyPixelInfo{}
}

// extractPlainTextWebURL looks for a "View … on the web at https://…" line
// in the first few hundred bytes of a plain-text email body.
func extractPlainTextWebURL(text string) string {
	top := text
	if len(top) > 500 {
		top = top[:500]
	}
	re := regexp.MustCompile(`(?i)(?:view|read)[^\n]{0,40}(?:web|browser|online)[^\n]{0,20}(?:at\s+)?(https://\S+)`)
	if m := re.FindStringSubmatch(top); m != nil {
		return strings.TrimRight(m[1], ".,;)")
	}
	return ""
}

// cidImgRe matches <img ...src="cid:XYZ"...> tags (with or without alt).
var cidImgRe = regexp.MustCompile(`(?i)<img\b([^>]*?)src="cid:([^"]+)"([^>]*?)>`)

// emptyAltRe matches alt="" or alt=” (empty alt attribute).
var emptyAltRe = regexp.MustCompile(`(?i)\s*alt=["']\s*["']`)

// injectCIDAlt adds alt="filename" to <img src="cid:..."> tags that lack an alt
// attribute or have an empty alt="", so that html-to-markdown produces
// ![filename](cid:...) instead of ![](cid:...) which cleanMarkdown would strip.
func injectCIDAlt(html string, cidToName map[string]string) string {
	return cidImgRe.ReplaceAllStringFunc(html, func(m string) string {
		parts := cidImgRe.FindStringSubmatch(m)
		if parts == nil {
			return m
		}
		cid := parts[2]
		name := "image"
		if n, ok := cidToName[cid]; ok {
			name = n
		}
		full := parts[0]
		attrs := parts[1] + parts[3]
		lAttrs := strings.ToLower(attrs)
		if strings.Contains(lAttrs, "alt=") {
			// Replace empty alt="" with alt="filename"
			if emptyAltRe.MatchString(full) {
				return emptyAltRe.ReplaceAllString(full, ` alt="`+name+`"`)
			}
			// Non-empty alt already present — keep it
			return m
		}
		// No alt at all — inject one
		before, after := parts[1], parts[3]
		return `<img` + before + `alt="` + name + `" src="cid:` + cid + `"` + after + `>`
	})
}

// htmlToMarkdown converts an HTML email body to Markdown so glamour can render
// it with proper formatting: bold, italic, links, headings, lists, and image
// placeholders (![alt](url) → [Image: alt] in the terminal).
func htmlToMarkdown(h string) (string, SpyPixelInfo) {
	// Detect spy pixels on raw HTML before conversion (size/visibility heuristics).
	spy := detectSpyPixels(h)

	// Remove <wbr> tags and join newlines inside href/src attribute values.
	// Newsletter services (Substack, Mailchimp) insert line breaks inside URLs
	// for HTML rendering; html-to-markdown preserves them, breaking link syntax.
	h = regexp.MustCompile(`<wbr\s*/?>|&ZeroWidthSpace;`).ReplaceAllString(h, "")
	// Collapse whitespace (including newlines) inside href="..." and src="..."
	reAttr := regexp.MustCompile(`(?s)((?:href|src)=")(.*?)(")`)
	h = reAttr.ReplaceAllStringFunc(h, func(m string) string {
		parts := reAttr.FindStringSubmatch(m)
		if len(parts) != 4 {
			return m
		}
		clean := regexp.MustCompile(`\s+`).ReplaceAllString(parts[2], "")
		return parts[1] + clean + parts[3]
	})

	converter := htmlmd.NewConverter("", true, nil)
	converter.AddRules(sizedImageRule)
	result, err := converter.ConvertString(h)
	if err != nil {
		return stripHTMLFallback(h), spy
	}
	return cleanMarkdown(strings.TrimSpace(result)), spy
}

// sizedImageRule mirrors html-to-markdown's default <img> rule but carries an
// explicit width/height (attribute or inline style, px) as the image title in
// the form "WxH" — e.g. ![Logo](https://x/logo.png "70x70"). Markdown has no
// image size, so without this a signature logo constrained to 70px comes back
// at its natural size in every reply that quotes it. render.ToHTML turns the
// marker back into width/height attributes; the marker is plain CommonMark, so
// drafts and the editor round-trip it unchanged.
var sizedImageRule = htmlmd.Rule{
	Filter: []string{"img"},
	Replacement: func(content string, selec *goquery.Selection, opt *htmlmd.Options) *string {
		src := strings.TrimSpace(selec.AttrOr("src", ""))
		if src == "" {
			return htmlmd.String("")
		}
		src = opt.GetAbsoluteURL(selec, src, "")
		alt := strings.ReplaceAll(selec.AttrOr("alt", ""), "\n", " ")
		w := imageDimension(selec, "width")
		h := imageDimension(selec, "height")
		text := "![" + alt + "](" + src
		if w != "" || h != "" {
			text += ` "` + w + "x" + h + `"`
		}
		text += ")"
		return &text
	},
}

var stylePxRe = map[string]*regexp.Regexp{
	"width":  regexp.MustCompile(`(?i)(?:^|;)\s*width\s*:\s*(\d+)px`),
	"height": regexp.MustCompile(`(?i)(?:^|;)\s*height\s*:\s*(\d+)px`),
}
var digitsRe = regexp.MustCompile(`^\d+$`)

// imageDimension returns the pixel value of an <img>'s width/height from the
// attribute ("70", "70px") or the inline style ("width:70px"), else "".
func imageDimension(selec *goquery.Selection, dim string) string {
	if v := strings.TrimSuffix(strings.TrimSpace(selec.AttrOr(dim, "")), "px"); digitsRe.MatchString(v) {
		return v
	}
	if m := stylePxRe[dim].FindStringSubmatch(selec.AttrOr("style", "")); m != nil {
		return m[1]
	}
	return ""
}

// SpyPixelInfo holds the results of tracking pixel detection.
// SpyPixelInfo holds the results of tracking pixel detection.
type SpyPixelInfo struct {
	Count   int      // number of tracking pixels detected
	Domains []string // unique tracker domains extracted from pixel URLs
}

// reSpyPixel matches <img> tags that look like tracking pixels in raw HTML:
//   - empty or whitespace-only alt attribute
//   - AND at least one of: width/height of 0 or 1, display:none, visibility:hidden,
//     or known tracker URL patterns (track/open, pixel, beacon).
//
// This avoids false positives on legitimate decorative images or image-only buttons.
var reSpyPixel = regexp.MustCompile(`(?i)<img\b[^>]*\bsrc="(https?://[^"]+)"[^>]*>`)

// isSpyPixel checks if an <img> tag is a tracking pixel based on heuristics.
func isSpyPixel(tag string) bool {
	// Must have empty or missing alt to be considered a tracker.
	// Match alt="non-empty-content" — if present, it's a real image.
	hasNonEmptyAlt := regexp.MustCompile(`(?i)\balt=["'][^"']+["']`).MatchString(tag)
	if hasNonEmptyAlt {
		return false
	}
	// Check size heuristics: only flag as spy pixel when BOTH dimensions are
	// ≤1 (true 1×1 pixel), or when just one dimension is given and it's 0–1.
	// Images like 40×1 or 1×50 are layout spacers, not trackers.
	reW := regexp.MustCompile(`(?i)\bwidth=["']?(\d+)`)
	reH := regexp.MustCompile(`(?i)\bheight=["']?(\d+)`)
	wMatch := reW.FindStringSubmatch(tag)
	hMatch := reH.FindStringSubmatch(tag)
	hasW := len(wMatch) >= 2
	hasH := len(hMatch) >= 2
	isTiny := func(s string) bool { return s == "0" || s == "1" }
	if hasW && hasH && isTiny(wMatch[1]) && isTiny(hMatch[1]) {
		return true
	}
	if hasW && !hasH && isTiny(wMatch[1]) {
		return true
	}
	if hasH && !hasW && isTiny(hMatch[1]) {
		return true
	}
	// Check CSS hiding: display:none, visibility:hidden
	if regexp.MustCompile(`(?i)(?:display\s*:\s*none|visibility\s*:\s*hidden)`).MatchString(tag) {
		return true
	}
	// Check against the curated tracker denylist (60+ services, 200+ patterns).
	src := reSpyPixel.FindStringSubmatch(tag)
	if len(src) >= 2 {
		u := strings.ToLower(src[1])
		for _, p := range KnownTrackerPatterns {
			if strings.Contains(u, strings.ToLower(p)) {
				return true
			}
		}
	}
	return false
}

// detectSpyPixels scans raw HTML for tracking pixel <img> tags.
func detectSpyPixels(html string) SpyPixelInfo {
	var spy SpyPixelInfo
	// Find all <img> tags
	reImg := regexp.MustCompile(`(?i)<img\b[^>]*>`)
	tags := reImg.FindAllString(html, -1)
	seen := make(map[string]bool)
	for _, tag := range tags {
		if isSpyPixel(tag) {
			spy.Count++
			src := reSpyPixel.FindStringSubmatch(tag)
			if len(src) >= 2 {
				// Try to attribute to a known service first, fall back to domain/path.
				if name := IdentifyTracker(src[1]); name != "" && !seen[name] {
					seen[name] = true
					spy.Domains = append(spy.Domains, name)
				} else if label := domainPathLabel(src[1]); label != "" && !seen[label] {
					seen[label] = true
					spy.Domains = append(spy.Domains, label)
				}
			}
		}
	}
	return spy
}

// reEmptyImg matches empty markdown image tags produced from tracking pixels.
var reEmptyImg = regexp.MustCompile(`!\[\s*\]\(([^)]*)\)`)

// cleanMarkdown post-processes html-to-markdown output to remove newsletter
// noise: invisible Unicode spacers, empty images, bare URL lines, and
// excessive blank lines.
func cleanMarkdown(s string) string {
	// 1. Strip invisible Unicode characters used as email preheader spacers:
	//    U+034F COMBINING GRAPHEME JOINER, U+00AD SOFT HYPHEN,
	//    U+200B ZERO WIDTH SPACE, U+200C/D ZWNJ/ZWJ, U+FEFF BOM
	reInvis := regexp.MustCompile(`[\x{034F}\x{00AD}\x{200B}\x{200C}\x{200D}\x{FEFF}]+`)
	s = reInvis.ReplaceAllString(s, "")

	// 2. Remove empty image tags: ![](...) or ![  ](...)
	s = reEmptyImg.ReplaceAllString(s, "")

	// 3. Remove empty link anchors left behind when image-only links are cleaned:
	//    [](url) or [  ](url)
	reEmptyLink := regexp.MustCompile(`\[\s*\]\([^)]*\)`)
	s = reEmptyLink.ReplaceAllString(s, "")

	// 4. Remove lines that are only a bare URL (no surrounding text).
	//    These come from <a href="url"><img/></a> after the image is stripped,
	//    or from Substack's share/subscribe buttons whose text was an image.
	reBareURL := regexp.MustCompile(`(?m)^https?://\S+$`)
	s = reBareURL.ReplaceAllString(s, "")

	// 5. Remove lines that are only whitespace — including U+00A0 (&nbsp;) which
	//    &nbsp; gets decoded to and is NOT matched by \s in Go's regexp.
	reWhitespaceOnly := regexp.MustCompile("(?m)^[ \t\u00A0\u202F\u2003\u2009]+$")
	s = reWhitespaceOnly.ReplaceAllString(s, "")

	// 6. Collapse 3+ consecutive blank lines to 2
	reExcessBlank := regexp.MustCompile(`\n{4,}`)
	s = reExcessBlank.ReplaceAllString(s, "\n\n\n")

	return strings.TrimSpace(s)
}

// extractDomain pulls the hostname from a URL string, returning "" on failure.
func extractDomain(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if !strings.HasPrefix(rawURL, "http") {
		return ""
	}
	// Simple extraction: skip past "://" and take until next "/" or end.
	after := rawURL
	if i := strings.Index(rawURL, "://"); i >= 0 {
		after = rawURL[i+3:]
	}
	if i := strings.IndexByte(after, '/'); i >= 0 {
		after = after[:i]
	}
	// Strip port if present.
	if i := strings.LastIndexByte(after, ':'); i >= 0 {
		after = after[:i]
	}
	return after
}

// domainPathLabel returns "domain/../lastSegment" for a URL, e.g.
// "https://Sync.us7.list-manage.com/track/open.php?u=..." → "Sync.us7.list-manage.com/../open.php"
func domainPathLabel(rawURL string) string {
	domain := extractDomain(rawURL)
	if domain == "" {
		return ""
	}
	// Extract path: everything after domain, before query.
	after := rawURL
	if i := strings.Index(rawURL, "://"); i >= 0 {
		after = rawURL[i+3:]
	}
	path := ""
	if i := strings.IndexByte(after, '/'); i >= 0 {
		path = after[i:]
	}
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	// Get last meaningful path segment.
	path = strings.TrimRight(path, "/")
	if path == "" {
		return domain
	}
	last := path
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		last = path[i+1:]
	}
	if last == "" {
		return domain
	}
	if len(last) > 10 {
		last = "…" + last[len(last)-10:]
	}
	return domain + "/../" + last
}

// normalizePlainText prepares a plain-text email body for glamour rendering.
// Glamour treats single \n as paragraph continuation (Markdown spec), so bare
// line breaks in plain-text emails collapse into run-on text. We add two
// trailing spaces before each single newline, which Markdown treats as a hard
// line break, preserving the original layout.
func normalizePlainText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	// Add hard-break markers before single newlines (not before blank lines).
	var b strings.Builder
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		b.WriteString(line)
		if i < len(lines)-1 {
			next := lines[i+1]
			if next == "" {
				// Blank line: keep as paragraph separator (no trailing spaces needed)
				b.WriteByte('\n')
			} else {
				// Single newline: add trailing double-space for Markdown hard break
				b.WriteString("  \n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// stripHTMLFallback is the last-resort plain-text extractor when the
// html-to-markdown converter fails.
func stripHTMLFallback(h string) string {
	reBlock := regexp.MustCompile(`(?is)<(style|script)[^>]*>.*?</(style|script)>`)
	h = reBlock.ReplaceAllString(h, "")
	reNewline := regexp.MustCompile(`(?i)</(p|div|br|li|tr|h[1-6]|blockquote)>`)
	h = reNewline.ReplaceAllString(h, "\n")
	reTags := regexp.MustCompile(`<[^>]+>`)
	h = reTags.ReplaceAllString(h, "")
	lines := strings.Split(h, "\n")
	var out []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// isNetErr reports whether err looks like a transient network failure that
// should trigger a reconnect. Covers:
//   - net.ErrClosed / io.EOF / io.ErrUnexpectedEOF (typed checks)
//   - any error implementing net.Error with Timeout() == true
//   - common substring patterns from TLS, syscall, and DNS layers that don't
//     unwrap cleanly to a typed sentinel
func isNetErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	s := err.Error()
	patterns := []string{
		"use of closed network connection",
		"connection reset by peer",
		"broken pipe",
		"EOF",
		"i/o timeout",
		"connection timed out",
		"connection refused",
		"no route to host",
		"network is unreachable",
		"tls: ",          // generic TLS failures (tls: connection lost, etc.)
		"unexpected EOF", // some libs format EOF differently
	}
	for _, p := range patterns {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}
