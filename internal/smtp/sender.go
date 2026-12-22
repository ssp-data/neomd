// Package smtp handles outgoing email via SMTP.
// Sends multipart/alternative (text/plain + text/html) so recipients
// get clickable links and formatted output while you write pure Markdown.
//
// Email format separation: Markdown input is converted to TWO independent formats:
//   - Plain text: Callouts formatted as emoji text without blockquotes (> [!note] → 📘 Note)
//   - HTML: Full goldmark rendering with styled callout boxes
//
// These formats never mix - each is derived independently from the markdown source.
// Plain text removes blockquote markers because terminal renderers would strip them anyway.
package smtp

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sspaeti/neomd/internal/mailtls"
	"github.com/sspaeti/neomd/internal/render"
)

// imgSrcRe matches <img src="/absolute/path"> produced by goldmark for local paths.
var imgSrcRe = regexp.MustCompile(`<img\s[^>]*src="(/[^"]+)"`)

// imgSrcHTTPRe matches <img src="https://..."> for remote images (e.g. in HTML signatures).
var imgSrcHTTPRe = regexp.MustCompile(`<img\s[^>]*src="(https?://[^"]+)"`)

// Config holds outgoing mail settings.
type Config struct {
	Host        string // e.g. "smtp.example.com"
	Port        string // e.g. "587" (STARTTLS) or "465" (TLS)
	User        string
	Password    string
	From        string // "Name <email>"
	STARTTLS    bool   // User's explicit starttls config preference
	TLSCertFile string // optional PEM CA/cert for self-signed local bridges

	// TokenSource is used for OAuth2 accounts instead of Password.
	TokenSource func() (string, error)
}

func (c Config) auth(host string) (smtp.Auth, error) {
	if c.TokenSource != nil {
		token, err := c.TokenSource()
		if err != nil {
			return nil, fmt.Errorf("get OAuth2 token: %w", err)
		}
		return &xoauth2Auth{user: c.User, token: token}, nil
	}
	return smtp.PlainAuth("", c.User, c.Password, host), nil
}

type xoauth2Auth struct {
	user  string
	token string
}

func (a *xoauth2Auth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	ir := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", a.user, a.token)
	return "XOAUTH2", []byte(ir), nil
}

func (a *xoauth2Auth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil
	}
	return nil, nil
}

// prepareEmailBodies converts markdown to both plain text and HTML for multipart/alternative emails.
// This separation ensures we never mix the two formats - plain text gets readable callout formatting,
// HTML gets full goldmark rendering with styled callout boxes.
func prepareEmailBodies(markdownBody string) (plainText, htmlBody string, err error) {
	// Plain text part: Format callouts as emoji text without blockquotes (> [!note] → 📘 Note)
	// Blockquote markers are removed because terminal renderers strip them during display anyway.
	plainText = render.FormatCalloutsForPlainText(markdownBody)
	// Images become "[Image: name]" — the plain part must not leak local
	// paths or cid: references (drafts keep the raw markdown; see BuildDraftMessage).
	plainText = render.ImagePlaceholdersForPlainText(plainText)

	// HTML part: Full goldmark rendering with styled callout boxes
	htmlBody, err = render.ToHTML(markdownBody)
	if err != nil {
		return "", "", fmt.Errorf("markdown to html: %w", err)
	}

	return plainText, htmlBody, nil
}

// Send composes and sends an email.
// markdownBody is converted to both plain text and HTML (multipart/alternative).
// cc and bcc may be empty. BCC recipients receive the email but are not visible
// in the message headers (standard BCC privacy behaviour).
// attachments is a list of local file paths (may be nil).
func Send(cfg Config, to, cc, bcc, subject, markdownBody string, attachments []string) error {
	// Convert markdown to both formats (plain text with formatted callouts, HTML with styled boxes)
	plainText, htmlBody, err := prepareEmailBodies(markdownBody)
	if err != nil {
		return err
	}

	// BCC is intentionally NOT passed to buildMessage — it must not appear in headers.
	raw, err := buildMessage(cfg.From, to, cc, subject, plainText, htmlBody, attachments)
	if err != nil {
		return fmt.Errorf("build message: %w", err)
	}

	seen := make(map[string]bool)
	var toAddrs []string
	for _, field := range []string{to, cc, bcc} {
		for _, addr := range strings.Split(field, ",") {
			if a := extractAddr(strings.TrimSpace(addr)); a != "" && !seen[a] {
				seen[a] = true
				toAddrs = append(toAddrs, a)
			}
		}
	}
	fromAddr := extractAddr(cfg.From)

	auth, err := cfg.auth(cfg.Host)
	if err != nil {
		return err
	}
	addr := cfg.Host + ":" + cfg.Port
	tlsCfg, err := mailtls.Config(cfg.Host, cfg.TLSCertFile)
	if err != nil {
		return err
	}
	if inferSMTPUseTLS(cfg.Port, cfg.STARTTLS) {
		return sendTLS(addr, cfg, tlsCfg, auth, fromAddr, toAddrs, raw)
	}
	return sendSTARTTLS(addr, cfg, tlsCfg, auth, fromAddr, toAddrs, raw)
}

// SendRaw delivers a pre-built raw MIME message (e.g. from BuildMessage).
// toAddrs must include all RCPT TO recipients (To + CC + BCC combined).
// This lets the caller build the message once and reuse it (e.g. to save to Sent).
func SendRaw(cfg Config, toAddrs []string, raw []byte) error {
	fromAddr := extractAddr(cfg.From)
	auth, err := cfg.auth(cfg.Host)
	if err != nil {
		return err
	}
	addr := cfg.Host + ":" + cfg.Port
	tlsCfg, err := mailtls.Config(cfg.Host, cfg.TLSCertFile)
	if err != nil {
		return err
	}
	if inferSMTPUseTLS(cfg.Port, cfg.STARTTLS) {
		return sendTLS(addr, cfg, tlsCfg, auth, fromAddr, toAddrs, raw)
	}
	return sendSTARTTLS(addr, cfg, tlsCfg, auth, fromAddr, toAddrs, raw)
}

// inferSMTPUseTLS determines whether to use implicit TLS or STARTTLS based on
// port and user config. Returns true for TLS, false for STARTTLS.
//
// Logic:
//   - If userSTARTTLS is true: always use STARTTLS (user explicitly enabled it)
//   - Standard ports: 465 → TLS, 587 → STARTTLS
//   - Non-standard ports: default to TLS (e.g., Proton Mail Bridge on 1025 uses STARTTLS,
//     but user must set starttls=true for that)
func inferSMTPUseTLS(port string, userSTARTTLS bool) bool {
	if userSTARTTLS {
		// User explicitly set starttls=true in config — use STARTTLS.
		return false
	}
	switch port {
	case "465":
		return true // SMTPS (implicit TLS)
	case "587":
		return false // Submission with STARTTLS (modern standard)
	default:
		// Non-standard port: default to TLS for security.
		// User must explicitly set starttls=true if their provider uses STARTTLS.
		return true
	}
}

// sendSTARTTLS sends via STARTTLS upgrade (port 587).
func sendSTARTTLS(addr string, cfg Config, tlsCfg *tls.Config, auth smtp.Auth, from string, to []string, msg []byte) error {
	err := sendSTARTTLSWithConfig(addr, cfg.Host, tlsCfg, auth, from, to, msg)
	if err != nil && mailtls.ShouldRetryInsecureLocalhost(cfg.Host, cfg.TLSCertFile, err) {
		return sendSTARTTLSWithConfig(addr, cfg.Host, mailtls.InsecureLocalhostConfig(cfg.Host), auth, from, to, msg)
	}
	return err
}

// SMTP timeouts prevent a stalled server or dropped connection from wedging
// the TUI's pre-send "Sending…" state indefinitely. Package vars so tests can
// shorten them.
//
// smtpIOTimeout is a STALL timeout, not a total budget: it is refreshed
// before DATA, before every smtpDataChunk of the message body and before the
// final reply (writeDataBody), so a slow-but-progressing upload of a large
// attachment on a weak uplink never times out, while a dead connection still
// fails within smtpIOTimeout.
var (
	smtpDialTimeout = 15 * time.Second
	smtpIOTimeout   = 60 * time.Second
	smtpDataChunk   = 32 * 1024
	// smtpWriteBuffer caps the kernel socket send buffer so "write returned"
	// tracks what actually left the machine. Without it Linux autotunes up to
	// several MB: the last chunks vanish into the buffer at once and the
	// final-reply wait would have to cover draining them on a slow uplink.
	// 1 MB still allows ~80 Mbit/s at 100 ms RTT.
	smtpWriteBuffer = 1 << 20
)

// dialSMTP opens the TCP connection with the dial timeout and the capped
// send buffer (see smtpWriteBuffer).
func dialSMTP(addr string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", addr, smtpDialTimeout)
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok && smtpWriteBuffer > 0 {
		_ = tc.SetWriteBuffer(smtpWriteBuffer)
	}
	return conn, nil
}

// dialSMTPTLS dials addr and completes an implicit-TLS handshake within
// smtpDialTimeout (same semantics as tls.Dial, incl. ServerName from addr).
// It also returns the raw TCP connection for writeDataBody.
func dialSMTPTLS(addr string, tlsCfg *tls.Config) (*tls.Conn, net.Conn, error) {
	raw, err := dialSMTP(addr)
	if err != nil {
		return nil, nil, err
	}
	cfg := tlsCfg.Clone()
	if cfg == nil {
		cfg = &tls.Config{}
	}
	if cfg.ServerName == "" && !cfg.InsecureSkipVerify {
		if h, _, splitErr := net.SplitHostPort(addr); splitErr == nil {
			cfg.ServerName = h
		}
	}
	conn := tls.Client(raw, cfg)
	_ = raw.SetDeadline(time.Now().Add(smtpDialTimeout))
	if err := conn.Handshake(); err != nil {
		raw.Close()
		return nil, nil, err
	}
	return conn, raw, nil
}

// writeDataBody issues DATA, streams msg in smtpDataChunk pieces (refreshing
// conn's deadline before each one) and waits for the server's final reply
// under a fresh deadline. conn is the raw TCP connection under the SMTP
// session (deadlines set on it also bound a tls.Conn layered on top).
//
// On any error the raw connection is closed right away: after a write
// timeout, tls.Conn.Close (via the caller's deferred c.Close) would otherwise
// try to send a close_notify alert into the full socket buffer under its own
// 5 s deadline, delaying the "Send failed" message for no benefit.
func writeDataBody(conn net.Conn, c *smtp.Client, msg []byte) (err error) {
	defer func() {
		if err != nil {
			conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(smtpIOTimeout))
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	for rest := msg; len(rest) > 0; {
		n := smtpDataChunk
		if n > len(rest) {
			n = len(rest)
		}
		_ = conn.SetDeadline(time.Now().Add(smtpIOTimeout))
		if _, err := w.Write(rest[:n]); err != nil {
			return fmt.Errorf("write message: %w", err)
		}
		rest = rest[n:]
	}
	// Close flushes the buffered tail and waits for the server's 250: the
	// server may still be draining up to smtpWriteBuffer and then scanning a
	// big message (spam/virus), so this wait gets twice the stall timeout.
	_ = conn.SetDeadline(time.Now().Add(2 * smtpIOTimeout))
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP end of DATA: %w", err)
	}
	return nil
}

// sendTLS sends via implicit TLS (port 465 / SMTPS).
func sendTLS(addr string, cfg Config, tlsCfg *tls.Config, auth smtp.Auth, from string, to []string, msg []byte) error {
	conn, raw, err := dialSMTPTLS(addr, tlsCfg)
	if err != nil {
		if mailtls.ShouldRetryInsecureLocalhost(cfg.Host, cfg.TLSCertFile, err) {
			conn, raw, err = dialSMTPTLS(addr, mailtls.InsecureLocalhostConfig(cfg.Host))
		}
		if err != nil {
			return fmt.Errorf("TLS dial %s: %w", addr, err)
		}
	}
	_ = conn.SetDeadline(time.Now().Add(smtpIOTimeout))

	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMTP new client: %w", err)
	}
	defer c.Close()

	if err := c.Auth(auth); err != nil {
		return fmt.Errorf("SMTP auth: %w", err)
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %w", err)
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return fmt.Errorf("SMTP RCPT TO %s: %w", r, err)
		}
	}
	return writeDataBody(raw, c, msg)
}

func sendSTARTTLSWithConfig(addr, host string, tlsCfg *tls.Config, auth smtp.Auth, from string, to []string, msg []byte) error {
	conn, err := dialSMTP(addr)
	if err != nil {
		return fmt.Errorf("SMTP dial %s: %w", addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(smtpIOTimeout))
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMTP dial %s: %w", addr, err)
	}
	defer c.Close()

	if ok, _ := c.Extension("STARTTLS"); !ok {
		return fmt.Errorf("SMTP server %s does not support STARTTLS", addr)
	}
	if err := c.StartTLS(tlsCfg); err != nil {
		return fmt.Errorf("SMTP STARTTLS %s: %w", addr, err)
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); ok {
			if err := c.Auth(auth); err != nil {
				return fmt.Errorf("SMTP auth: %w", err)
			}
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %w", err)
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return fmt.Errorf("SMTP RCPT TO %s: %w", r, err)
		}
	}
	return writeDataBody(conn, c, msg)
}

// BuildMessage constructs a raw MIME message suitable for SMTP DATA or IMAP APPEND.
// BCC must not be passed — it must never appear in message headers.
// When attachments is non-empty the message is wrapped in multipart/mixed;
// otherwise the structure is unchanged (multipart/alternative only).
// htmlSignature, if non-empty, replaces the HTMLSignaturePlaceholder paragraph
// in the HTML part, or is injected before </body> when there is none.
func BuildMessage(from, to, cc, subject, markdownBody string, attachments []string, htmlSignature string) ([]byte, error) {
	return BuildMessageWithThreading(from, to, cc, subject, markdownBody, attachments, htmlSignature, "", "")
}

// BuildMessageWithThreading builds a MIME message with optional threading headers (In-Reply-To, References).
// Used for replies and forwards to maintain proper email conversation threading.
func BuildMessageWithThreading(from, to, cc, subject, markdownBody string, attachments []string, htmlSignature, inReplyTo, references string) ([]byte, error) {
	// Convert markdown to both formats (plain text with formatted callouts, HTML with styled boxes)
	plainText, htmlBody, err := prepareEmailBodies(markdownBody)
	if err != nil {
		return nil, err
	}
	// Place the HTML signature at the marker position (HTMLSignaturePlaceholder)
	// or before </body>; the placeholder is stripped from both parts even when
	// no signature is configured.
	htmlBody = InjectHTMLSignature(htmlBody, htmlSignature)
	plainText = StripHTMLSignaturePlaceholder(plainText)
	return buildMessageWithBCC(from, to, cc, "", subject, plainText, htmlBody, attachments, inReplyTo, buildRefChain(references, inReplyTo))
}

// buildRefChain appends inReplyTo to the original message's References chain,
// skipping the append when the chain already ends with it (defends against
// senders that include their own Message-ID in References).
func buildRefChain(references, inReplyTo string) string {
	if inReplyTo == "" {
		return references
	}
	if references == "" {
		return inReplyTo
	}
	if strings.HasSuffix(references, inReplyTo) {
		return references
	}
	return references + " " + inReplyTo
}

// BuildDraftMessage constructs a raw MIME draft for IMAP APPEND.
// Unlike SMTP delivery, drafts should retain the Bcc header so the user's
// intent survives round-tripping through Drafts.
// Drafts are stored as plain text only (no HTML conversion) to preserve the
// original markdown formatting exactly during save/load cycles.
func BuildDraftMessage(from, to, cc, bcc, subject, markdownBody string, attachments []string) ([]byte, error) {
	// Pass empty htmlBody to store plain text only; no threading headers for drafts
	return buildMessageWithBCC(from, to, cc, bcc, subject, markdownBody, "", attachments, "", "")
}

// WithBCCHeader returns a fresh copy of raw with a sanitized Bcc header added
// to the header block. Intended ONLY for archiving the user's own Sent-folder
// copy after SMTP delivery has already succeeded with the Bcc-free wire bytes;
// never pass the returned bytes to SendRaw.
func WithBCCHeader(raw []byte, bcc string) []byte {
	bcc = strings.TrimSpace(sanitizeHeaderValue(bcc))
	if bcc == "" {
		return raw
	}
	sep := bytes.Index(raw, []byte("\r\n\r\n"))
	if sep < 0 {
		return raw
	}
	line := "\r\nBcc: " + encodeAddressNames(bcc)
	out := make([]byte, 0, len(raw)+len(line))
	out = append(out, raw[:sep]...)
	out = append(out, line...)
	out = append(out, raw[sep:]...)
	return out
}

// BuildReactionMessage constructs a minimal reaction email with threading headers.
// Used for emoji reactions sent as replies to emails.
// markdownBody is converted to both plain text and HTML (multipart/alternative).
// inReplyTo is the Message-ID of the original email.
// references is the References chain from the original email (may be empty).
func BuildReactionMessage(from, to, cc, subject, markdownBody, inReplyTo, references string) ([]byte, error) {
	// Convert markdown to both formats (plain text with formatted callouts, HTML with styled boxes)
	plainText, htmlBody, err := prepareEmailBodies(markdownBody)
	if err != nil {
		return nil, err
	}

	// No attachments for reactions
	// Use formatted plain text for text/plain part, rendered HTML for text/html part (same as regular replies)
	return buildMessageWithBCC(from, to, cc, "", subject, plainText, htmlBody, nil, inReplyTo, buildRefChain(references, inReplyTo))
}

// inlineImage holds either a local file path or pre-fetched remote image data.
type inlineImage struct {
	path     string // local file path (set for goldmark local images)
	data     []byte // pre-fetched bytes (set for remote URL images)
	mimeType string // MIME type for remote images
	filename string // display name for remote images
	cid      string // without angle brackets, e.g. "img0.<hex>@example.com"
}

// buildMessage constructs a MIME message.
// Images referenced as <img src="/abs/path"> in htmlBody are embedded inline
// via multipart/related with Content-ID headers (standard inline image embedding).
// File attachments (non-image) are wrapped in multipart/mixed.
// MIME structure:
//   - no images, no files  → multipart/alternative
//   - files only           → multipart/mixed > multipart/alternative
//   - images only          → multipart/related > (multipart/alternative + inline images)
//   - images + files       → multipart/mixed > (multipart/related > alt+images) + files
func buildMessage(from, to, cc, subject, plainText, htmlBody string, attachments []string) ([]byte, error) {
	return buildMessageWithBCC(from, to, cc, "", subject, plainText, htmlBody, attachments, "", "")
}

func buildMessageWithBCC(from, to, cc, bcc, subject, plainText, htmlBody string, attachments []string, inReplyTo, references string) ([]byte, error) {
	// Validate From address can be parsed successfully
	domain, ok := extractDomain(from)
	if !ok {
		return nil, fmt.Errorf("invalid From address %q: cannot parse address for Message-ID (ensure address format is valid)", from)
	}
	// Headers must be 7-bit (RFC 5322). Display names arrive already decoded
	// (IMAP envelope, contacts, user input) and may carry non-ASCII text.
	from, to, cc, bcc = encodeAddressNames(from), encodeAddressNames(to), encodeAddressNames(cc), encodeAddressNames(bcc)

	// Content-IDs carry a per-message random tag: a fixed "img0@neomd" would
	// collide with the same id inside quoted earlier neomd mails, and the new
	// part would hijack every quoted image (RFC 2392 wants globally unique ids).
	cidTag, err := randomMsgID()
	if err != nil {
		return nil, err
	}
	newCID := func(n int) string { return fmt.Sprintf("img%d.%s@%s", n, cidTag, domain) }

	// First pass: local image paths (<img src="/abs/path">), assign CIDs.
	var inlines []inlineImage
	processedHTML := imgSrcRe.ReplaceAllStringFunc(htmlBody, func(match string) string {
		m := imgSrcRe.FindStringSubmatch(match)
		if len(m) < 2 {
			return match
		}
		srcAttr := m[1]
		// Goldmark URL-encodes the destination of `![](<path>)`, so paths
		// with spaces or other special characters arrive percent-encoded.
		// Decode back to the on-disk path for os.ReadFile.
		localPath := srcAttr
		if decoded, err := url.PathUnescape(srcAttr); err == nil {
			localPath = decoded
		}
		cid := newCID(len(inlines))
		inlines = append(inlines, inlineImage{path: localPath, cid: cid})
		return strings.Replace(match, `"`+srcAttr+`"`, `"cid:`+cid+`"`, 1)
	})

	// Second pass: remote URLs (<img src="https://...">) — fetched and embedded inline
	// so Gmail and other clients that block external images still show them.
	processedHTML = imgSrcHTTPRe.ReplaceAllStringFunc(processedHTML, func(match string) string {
		m := imgSrcHTTPRe.FindStringSubmatch(match)
		if len(m) < 2 {
			return match
		}
		rawURL := m[1]
		data, mimeType, err := fetchRemoteImage(rawURL)
		if err != nil {
			return match // leave URL as-is on fetch failure
		}
		filename := rawURL
		if idx := strings.LastIndex(rawURL, "/"); idx >= 0 {
			filename = rawURL[idx+1:]
		}
		if q := strings.IndexByte(filename, '?'); q >= 0 {
			filename = filename[:q]
		}
		if filename == "" {
			filename = "image"
		}
		cid := newCID(len(inlines))
		inlines = append(inlines, inlineImage{data: data, mimeType: mimeType, filename: filename, cid: cid})
		return strings.Replace(match, `"`+rawURL+`"`, `"cid:`+cid+`"`, 1)
	})

	altBoundary, err := randomBoundary()
	if err != nil {
		return nil, err
	}
	msgID, err := randomMsgID()
	if err != nil {
		return nil, err
	}

	var b bytes.Buffer
	// Every header value is stripped of CR/LF before writing: address fields
	// and threading IDs can carry attacker-influenced text (harvested contact
	// names, forwarded-message headers), and a smuggled newline would inject
	// arbitrary headers into the outgoing message. Subject is safe by
	// construction (QEncoding encodes control characters) but sanitized anyway.
	hdr := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, sanitizeHeaderValue(v)) }

	writeHeaders := func(contentType string) {
		hdr("From", from)
		hdr("To", to)
		if cc != "" {
			hdr("Cc", cc)
		}
		if bcc != "" {
			hdr("Bcc", bcc)
		}
		hdr("Subject", mime.QEncoding.Encode("utf-8", subject))
		hdr("Date", time.Now().Format(time.RFC1123Z))
		hdr("Message-ID", "<"+msgID+"@"+domain+">")
		// Threading headers for replies
		if inReplyTo != "" {
			hdr("In-Reply-To", inReplyTo)
		}
		if references != "" {
			hdr("References", references)
		}
		hdr("MIME-Version", "1.0")
		hdr("Content-Type", contentType)
		hdr("X-Mailer", "neomd")
		b.WriteString("\r\n")
	}

	hasFiles := len(attachments) > 0
	hasImages := len(inlines) > 0
	hasHTML := htmlBody != ""

	switch {
	case !hasHTML && !hasFiles:
		// Plain text only (drafts): simple text/plain message
		hdr("From", from)
		hdr("To", to)
		if cc != "" {
			hdr("Cc", cc)
		}
		if bcc != "" {
			hdr("Bcc", bcc)
		}
		hdr("Subject", mime.QEncoding.Encode("utf-8", subject))
		hdr("Date", time.Now().Format(time.RFC1123Z))
		hdr("Message-ID", "<"+msgID+"@"+domain+">")
		// Threading headers for replies
		if inReplyTo != "" {
			hdr("In-Reply-To", inReplyTo)
		}
		if references != "" {
			hdr("References", references)
		}
		hdr("MIME-Version", "1.0")
		hdr("Content-Type", "text/plain; charset=utf-8")
		hdr("Content-Transfer-Encoding", "quoted-printable")
		hdr("X-Mailer", "neomd")
		hdr("X-Neomd-Draft", "true")
		b.WriteString("\r\n")
		writeQP(&b, plainText)

	case !hasHTML && hasFiles:
		// Plain text + attachments (drafts with files): multipart/mixed
		mixedBoundary, err := randomBoundary()
		if err != nil {
			return nil, err
		}
		hdr("From", from)
		hdr("To", to)
		if cc != "" {
			hdr("Cc", cc)
		}
		if bcc != "" {
			hdr("Bcc", bcc)
		}
		hdr("Subject", mime.QEncoding.Encode("utf-8", subject))
		hdr("Date", time.Now().Format(time.RFC1123Z))
		hdr("Message-ID", "<"+msgID+"@"+domain+">")
		hdr("MIME-Version", "1.0")
		hdr("Content-Type", `multipart/mixed; boundary="`+mixedBoundary+`"`)
		hdr("X-Mailer", "neomd")
		hdr("X-Neomd-Draft", "true")
		b.WriteString("\r\n")
		fmt.Fprintf(&b, "--%s\r\n", mixedBoundary)
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		writeQP(&b, plainText)
		b.WriteString("\r\n")
		for _, path := range attachments {
			if err := writeAttachment(&b, mixedBoundary, path); err != nil {
				return nil, fmt.Errorf("attachment %s: %w", path, err)
			}
		}
		fmt.Fprintf(&b, "--%s--\r\n", mixedBoundary)

	case !hasImages && !hasFiles:
		// Simple: multipart/alternative only
		writeHeaders(`multipart/alternative; boundary="` + altBoundary + `"`)
		writeAltParts(&b, altBoundary, plainText, processedHTML)

	case hasFiles && !hasImages:
		// multipart/mixed > multipart/alternative + file attachments
		mixedBoundary, err := randomBoundary()
		if err != nil {
			return nil, err
		}
		writeHeaders(`multipart/mixed; boundary="` + mixedBoundary + `"`)
		fmt.Fprintf(&b, "--%s\r\n", mixedBoundary)
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", altBoundary)
		writeAltParts(&b, altBoundary, plainText, processedHTML)
		for _, path := range attachments {
			if err := writeAttachment(&b, mixedBoundary, path); err != nil {
				return nil, fmt.Errorf("attachment %s: %w", path, err)
			}
		}
		fmt.Fprintf(&b, "--%s--\r\n", mixedBoundary)

	case hasImages && !hasFiles:
		// multipart/related > multipart/alternative + inline images
		relBoundary, err := randomBoundary()
		if err != nil {
			return nil, err
		}
		writeHeaders(`multipart/related; boundary="` + relBoundary + `"`)
		fmt.Fprintf(&b, "--%s\r\n", relBoundary)
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", altBoundary)
		writeAltParts(&b, altBoundary, plainText, processedHTML)
		for _, img := range inlines {
			if err := writeInlineImage(&b, relBoundary, img); err != nil {
				return nil, fmt.Errorf("inline image %s: %w", img.path, err)
			}
		}
		fmt.Fprintf(&b, "--%s--\r\n", relBoundary)

	default:
		// multipart/mixed > multipart/related > (alt + images) + file attachments
		mixedBoundary, err := randomBoundary()
		if err != nil {
			return nil, err
		}
		relBoundary, err := randomBoundary()
		if err != nil {
			return nil, err
		}
		writeHeaders(`multipart/mixed; boundary="` + mixedBoundary + `"`)
		// related part
		fmt.Fprintf(&b, "--%s\r\n", mixedBoundary)
		fmt.Fprintf(&b, "Content-Type: multipart/related; boundary=\"%s\"\r\n\r\n", relBoundary)
		fmt.Fprintf(&b, "--%s\r\n", relBoundary)
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", altBoundary)
		writeAltParts(&b, altBoundary, plainText, processedHTML)
		for _, img := range inlines {
			if err := writeInlineImage(&b, relBoundary, img); err != nil {
				return nil, fmt.Errorf("inline image %s: %w", img.path, err)
			}
		}
		fmt.Fprintf(&b, "--%s--\r\n", relBoundary)
		// file attachments
		for _, path := range attachments {
			if err := writeAttachment(&b, mixedBoundary, path); err != nil {
				return nil, fmt.Errorf("attachment %s: %w", path, err)
			}
		}
		fmt.Fprintf(&b, "--%s--\r\n", mixedBoundary)
	}

	return b.Bytes(), nil
}

// fetchRemoteImage downloads a remote image URL and returns its bytes and MIME type.
// Uses a 10-second timeout so a slow CDN doesn't hang the send flow.
func fetchRemoteImage(rawURL string) ([]byte, string, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(rawURL) //nolint:noctx
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d fetching image", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	mimeType := resp.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	return data, mimeType, nil
}

// writeInlineImage appends a base64-encoded image part with Content-ID for inline display.
func writeInlineImage(b *bytes.Buffer, boundary string, img inlineImage) error {
	var data []byte
	var filename, mimeType string
	if img.path != "" {
		var err error
		data, err = os.ReadFile(img.path)
		if err != nil {
			return err
		}
		filename = filepath.Base(img.path)
		mimeType = mime.TypeByExtension(filepath.Ext(img.path))
	} else {
		data = img.data
		filename = img.filename
		mimeType = img.mimeType
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	filename = sanitizeFilenameParam(filename)

	fmt.Fprintf(b, "--%s\r\n", boundary)
	fmt.Fprintf(b, "Content-Type: %s; name=\"%s\"\r\n", mimeType, filename)
	fmt.Fprintf(b, "Content-ID: <%s>\r\n", img.cid)
	b.WriteString("Content-Disposition: inline\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")

	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		b.WriteString(enc[:76])
		b.WriteString("\r\n")
		enc = enc[76:]
	}
	if len(enc) > 0 {
		b.WriteString(enc)
		b.WriteString("\r\n")
	}
	return nil
}

// writeAltParts writes the text/plain and text/html parts into b using boundary.
func writeAltParts(b *bytes.Buffer, boundary, plainText, htmlBody string) {
	fmt.Fprintf(b, "--%s\r\n", boundary)
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n")
	b.WriteString("\r\n")
	writeQP(b, plainText)
	b.WriteString("\r\n")

	fmt.Fprintf(b, "--%s\r\n", boundary)
	b.WriteString("Content-Type: text/html; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n")
	b.WriteString("\r\n")
	writeQP(b, htmlBody)
	b.WriteString("\r\n")

	fmt.Fprintf(b, "--%s--\r\n", boundary)
}

// sanitizeHeaderValue removes CR/LF so no value can terminate its header line
// and inject additional headers (RFC 5322 header smuggling).
// encodeAddressNames makes a comma-separated address field ("Name <addr>,
// addr2") safe for a 7-bit header: non-ASCII display names are RFC 2047
// encoded (Q- or B-encoding chosen by net/mail), addresses are untouched.
// An all-ASCII field — including one that already carries encoded-words —
// is returned byte-for-byte, so existing output never changes. A field that
// net/mail cannot parse is returned unchanged rather than mangled.
func encodeAddressNames(field string) string {
	if isASCII(field) {
		return field
	}
	list, err := mail.ParseAddressList(field)
	if err != nil {
		return field
	}
	parts := make([]string, len(list))
	for i, a := range list {
		if isASCII(a.Name) {
			// Keep the original spelling for ASCII names (String() would add quotes).
			if a.Name == "" {
				parts[i] = a.Address
			} else {
				parts[i] = a.Name + " <" + a.Address + ">"
			}
			continue
		}
		parts[i] = a.String()
	}
	return strings.Join(parts, ", ")
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func sanitizeHeaderValue(v string) string {
	if !strings.ContainsAny(v, "\r\n") {
		return v
	}
	v = strings.ReplaceAll(v, "\r", "")
	return strings.ReplaceAll(v, "\n", " ")
}

// sanitizeFilenameParam makes a filename safe to embed in a quoted MIME
// parameter: CR/LF would smuggle headers, a double quote would terminate the
// parameter early. Filenames can be attacker-controlled (forwarding or
// re-sending a draft re-attaches parts under their original names).
func sanitizeFilenameParam(name string) string {
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\n", " ")
	return strings.ReplaceAll(name, `"`, "'")
}

// writeAttachment appends a single file as a base64-encoded MIME part.
func writeAttachment(b *bytes.Buffer, boundary, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	filename := sanitizeFilenameParam(filepath.Base(path))
	mimeType := mime.TypeByExtension(filepath.Ext(path))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	fmt.Fprintf(b, "--%s\r\n", boundary)
	fmt.Fprintf(b, "Content-Type: %s; name=\"%s\"\r\n", mimeType, filename)
	fmt.Fprintf(b, "Content-Disposition: attachment; filename=\"%s\"\r\n", filename)
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")

	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		b.WriteString(enc[:76])
		b.WriteString("\r\n")
		enc = enc[76:]
	}
	if len(enc) > 0 {
		b.WriteString(enc)
		b.WriteString("\r\n")
	}
	return nil
}

// writeQP writes s as simplified quoted-printable (ASCII passthrough,
// encodes only non-ASCII and special chars). Good enough for UTF-8 prose.
//
// RFC 2045 §6.7 requires that any space or tab immediately before a CRLF be
// encoded as =20 / =09 — otherwise SMTP relays may strip the whitespace,
// which mangles Markdown's two-trailing-spaces hard-break syntax.
func writeQP(b *bytes.Buffer, s string) {
	lineLen := 0
	// Look ahead at the next byte to decide if a space/tab is trailing.
	nextNonCR := func(i int) byte {
		for j := i + 1; j < len(s); j++ {
			if s[j] != '\r' {
				return s[j]
			}
		}
		return 0 // end of input — treat as trailing
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' {
			b.WriteString("\r\n")
			lineLen = 0
			continue
		}
		if c == '\r' {
			continue // CRLF handled above
		}
		// Trailing space/tab before a line break (or end of input) must be encoded.
		if (c == ' ' || c == '\t') && (nextNonCR(i) == '\n' || nextNonCR(i) == 0) {
			enc := fmt.Sprintf("=%02X", c)
			if lineLen+3 > 75 {
				b.WriteString("=\r\n")
				lineLen = 0
			}
			b.WriteString(enc)
			lineLen += 3
			continue
		}
		if (c >= 33 && c <= 126 && c != '=') || c == '\t' || c == ' ' {
			if lineLen >= 75 {
				b.WriteString("=\r\n")
				lineLen = 0
			}
			b.WriteByte(c)
			lineLen++
		} else {
			enc := fmt.Sprintf("=%02X", c)
			if lineLen+3 > 75 {
				b.WriteString("=\r\n")
				lineLen = 0
			}
			b.WriteString(enc)
			lineLen += 3
		}
	}
}

func randomBoundary() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "neomd-" + hex.EncodeToString(b), nil
}

func randomMsgID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// extractAddr pulls the bare email address from "Name <addr>" or "addr".
func extractAddr(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '<'); i >= 0 {
		j := strings.IndexByte(s, '>')
		if j > i {
			return s[i+1 : j]
		}
	}
	return s
}

// extractDomain extracts the domain part from a "Name <user@domain>" or "user@domain" address.
// Returns "localhost" as a safe fallback if no valid domain is found, though this should never
// happen in practice since the From address always comes from validated config.toml accounts.
//
// This is used for generating RFC-compliant Message-IDs with the sender's domain.
// RFC 5322 recommends (but does not require) that Message-IDs contain a fully qualified
// domain name controlled by the sender. Using the sender's domain ensures:
//   - Better spam filter compatibility
//   - Proper email threading across clients
//   - Domain reputation consistency
//
// Uses net/mail.ParseAddress for RFC 5322 compliant parsing.
//
// Examples:
//
//	"Simon Späti <simon@ssp.sh>" → "ssp.sh"
//	"alice@example.com"           → "example.com"
//	"invalid"                     → "localhost" (should never happen)
func extractDomain(from string) (string, bool) {
	// Use net/mail for RFC 5322 compliant address parsing
	addr, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil {
		// Parsing failed - invalid From address
		return "localhost", false
	}

	// Extract domain from the parsed address (user@domain)
	if idx := strings.LastIndex(addr.Address, "@"); idx >= 0 && idx < len(addr.Address)-1 {
		domain := addr.Address[idx+1:]
		if domain != "" {
			return domain, true
		}
	}

	// Parsed but no domain found (e.g., bare username without @)
	return "localhost", false
}
