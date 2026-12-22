package smtp

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sspaeti/neomd/internal/render"
)

// parseMIME parses raw message bytes into a mail.Message and its top-level
// media type and params. Fails the test on any error.
func parseMIME(t *testing.T, raw []byte) (*mail.Message, string, map[string]string) {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("ParseMediaType: %v", err)
	}
	return msg, mediaType, params
}

// readParts reads all parts from a multipart reader and returns them.
func readParts(t *testing.T, r *multipart.Reader) []*multipart.Part {
	t.Helper()
	var parts []*multipart.Part
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		parts = append(parts, p)
	}
	return parts
}

// create1x1PNG writes a minimal 1x1 red PNG to path.
func create1x1PNG(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create png: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
}

func TestBuildMessage_PlainOnly(t *testing.T) {
	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"Hello",
		"plain body",
		"<p>html body</p>",
		nil,
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	_, mediaType, params := parseMIME(t, raw)
	if mediaType != "multipart/alternative" {
		t.Fatalf("expected multipart/alternative, got %s", mediaType)
	}

	msg, _ := mail.ReadMessage(bytes.NewReader(raw))
	mr := multipart.NewReader(msg.Body, params["boundary"])
	parts := readParts(t, mr)

	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}

	ct0, _, _ := mime.ParseMediaType(parts[0].Header.Get("Content-Type"))
	ct1, _, _ := mime.ParseMediaType(parts[1].Header.Get("Content-Type"))

	if ct0 != "text/plain" {
		t.Errorf("part 0: expected text/plain, got %s", ct0)
	}
	if ct1 != "text/html" {
		t.Errorf("part 1: expected text/html, got %s", ct1)
	}
}

func TestBuildMessage_WithAttachment(t *testing.T) {
	dir := t.TempDir()
	attPath := filepath.Join(dir, "readme.txt")
	if err := os.WriteFile(attPath, []byte("file content"), 0644); err != nil {
		t.Fatal(err)
	}

	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"With attachment",
		"plain body",
		"<p>html body</p>",
		[]string{attPath},
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	_, mediaType, params := parseMIME(t, raw)
	if mediaType != "multipart/mixed" {
		t.Fatalf("expected multipart/mixed, got %s", mediaType)
	}

	msg, _ := mail.ReadMessage(bytes.NewReader(raw))
	mr := multipart.NewReader(msg.Body, params["boundary"])

	// Part 0: multipart/alternative
	part0, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 0: %v", err)
	}
	ct0, p0, _ := mime.ParseMediaType(part0.Header.Get("Content-Type"))
	if ct0 != "multipart/alternative" {
		t.Fatalf("first part: expected multipart/alternative, got %s", ct0)
	}
	// Read the nested alternative parts before advancing the outer reader.
	altMR := multipart.NewReader(part0, p0["boundary"])
	altParts := readParts(t, altMR)
	if len(altParts) != 2 {
		t.Fatalf("expected 2 alternative parts, got %d", len(altParts))
	}

	// Part 1: the file attachment
	part1, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 1: %v", err)
	}
	ct1, _, _ := mime.ParseMediaType(part1.Header.Get("Content-Type"))
	if ct1 != "text/plain" {
		t.Errorf("attachment content-type: expected text/plain, got %s", ct1)
	}
	disp := part1.Header.Get("Content-Disposition")
	if !strings.Contains(disp, "readme.txt") {
		t.Errorf("attachment disposition missing filename: %s", disp)
	}

	// Verify attachment content round-trips through base64
	attData, _ := io.ReadAll(part1)
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(attData)))
	if err != nil {
		t.Fatalf("decode attachment: %v", err)
	}
	if string(decoded) != "file content" {
		t.Errorf("attachment content: got %q, want %q", decoded, "file content")
	}

	// Verify no more parts
	if _, err := mr.NextPart(); err != io.EOF {
		t.Error("expected exactly 2 top-level parts")
	}
}

func TestBuildMessage_WithInlineImage(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "pixel.png")
	create1x1PNG(t, imgPath)

	// Use goldmark to convert markdown containing the image reference.
	markdown := fmt.Sprintf("![img](%s)", imgPath)
	htmlBody, err := render.ToHTML(markdown)
	if err != nil {
		t.Fatalf("ToHTML: %v", err)
	}

	// Verify goldmark produced an img tag with the local path.
	if !strings.Contains(htmlBody, fmt.Sprintf(`src="%s"`, imgPath)) {
		t.Fatalf("expected local img src in HTML, got:\n%s", htmlBody)
	}

	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"Inline image",
		markdown,
		htmlBody,
		nil,
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	_, mediaType, params := parseMIME(t, raw)
	if mediaType != "multipart/related" {
		t.Fatalf("expected multipart/related, got %s", mediaType)
	}

	msg, _ := mail.ReadMessage(bytes.NewReader(raw))
	mr := multipart.NewReader(msg.Body, params["boundary"])
	parts := readParts(t, mr)

	if len(parts) != 2 {
		t.Fatalf("expected 2 parts (alternative + inline image), got %d", len(parts))
	}

	// First part: multipart/alternative
	ct0, _, _ := mime.ParseMediaType(parts[0].Header.Get("Content-Type"))
	if ct0 != "multipart/alternative" {
		t.Errorf("first part: expected multipart/alternative, got %s", ct0)
	}

	// Second part: inline image with Content-ID
	ct1, _, _ := mime.ParseMediaType(parts[1].Header.Get("Content-Type"))
	if ct1 != "image/png" {
		t.Errorf("image part: expected image/png, got %s", ct1)
	}
	cid := parts[1].Header.Get("Content-Id")
	if cid == "" {
		t.Error("image part missing Content-ID header")
	}
	if !regexp.MustCompile(`^<img0\.[0-9a-f]{8,}@`).MatchString(cid) {
		t.Errorf("unexpected Content-ID: %s (want unique img0.<hex>@domain)", cid)
	}

	// Verify the HTML was rewritten from local path to cid:
	if strings.Contains(string(raw), fmt.Sprintf(`src="%s"`, imgPath)) {
		t.Error("HTML still contains local path instead of cid: reference")
	}
	if !strings.Contains(string(raw), "cid:"+strings.Trim(cid, "<>")) {
		t.Error("HTML does not reference the image part's Content-ID")
	}
}

// Regression: a local image whose path contains spaces (written by
// extractInlineAttachments as `![](<path>)` so goldmark accepts it) must
// still embed inline. Goldmark percent-encodes the destination, so the
// path captured from <img src="..."> needs URL-unescaping before
// os.ReadFile, otherwise the image is silently lost from the sent mail.
func TestBuildMessage_InlineImagePathWithSpaces(t *testing.T) {
	dir := t.TempDir()
	subdir := filepath.Join(dir, "a folder with spaces")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	imgPath := filepath.Join(subdir, "img with space.png")
	create1x1PNG(t, imgPath)

	// extractInlineAttachments emits angle-bracket CommonMark form so the
	// path with spaces is accepted as an image destination.
	markdown := fmt.Sprintf("![](<%s>)", imgPath)
	htmlBody, err := render.ToHTML(markdown)
	if err != nil {
		t.Fatalf("ToHTML: %v", err)
	}

	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"Inline image with spaces",
		markdown,
		htmlBody,
		nil,
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	m := cidRe.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("expected inline image part with unique Content-ID, got:\n%s", raw)
	}
	if !strings.Contains(string(raw), "cid:"+string(m[1])) {
		t.Errorf("expected cid reference in HTML, got:\n%s", raw)
	}
}

func TestBuildMessage_Headers(t *testing.T) {
	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"Test Subject",
		"body",
		"<p>body</p>",
		nil,
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	msg, _, _ := parseMIME(t, raw)

	checks := map[string]string{
		"From":         "Alice <alice@example.com>",
		"To":           "Bob <bob@example.com>",
		"MIME-Version": "1.0",
		"X-Mailer":     "neomd",
	}
	for hdr, want := range checks {
		got := msg.Header.Get(hdr)
		if got != want {
			t.Errorf("header %s: got %q, want %q", hdr, got, want)
		}
	}

	// Subject is Q-encoded, verify it decodes correctly
	subj := msg.Header.Get("Subject")
	if subj == "" {
		t.Error("Subject header missing")
	}

	// Date must be present and non-empty
	if msg.Header.Get("Date") == "" {
		t.Error("Date header missing")
	}

	// Message-ID must be present and use the sender's domain
	msgID := msg.Header.Get("Message-Id")
	if msgID == "" {
		t.Error("Message-ID header missing")
	}
	// Message-ID should contain @example.com (sender's domain), not @neomd
	if !strings.Contains(msgID, "@example.com>") {
		t.Errorf("Message-ID should contain sender's domain @example.com, got: %s", msgID)
	}
	if strings.Contains(msgID, "@neomd>") {
		t.Errorf("Message-ID should not contain hardcoded @neomd, got: %s", msgID)
	}
}

func TestBuildMessage_CCHeader(t *testing.T) {
	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"Carol <carol@example.com>",
		"CC test",
		"body",
		"<p>body</p>",
		nil,
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	msg, _, _ := parseMIME(t, raw)
	cc := msg.Header.Get("Cc")
	if cc != "Carol <carol@example.com>" {
		t.Errorf("Cc header: got %q, want %q", cc, "Carol <carol@example.com>")
	}
}

func TestBuildMessage_NoBccInHeaders(t *testing.T) {
	// buildMessage does not accept a bcc parameter, so Bcc should never appear.
	raw, err := buildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"No BCC",
		"body",
		"<p>body</p>",
		nil,
	)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}

	msg, _, _ := parseMIME(t, raw)
	if bcc := msg.Header.Get("Bcc"); bcc != "" {
		t.Errorf("Bcc header should be absent, got %q", bcc)
	}

	// Also scan raw bytes for any Bcc header line
	if strings.Contains(strings.ToLower(string(raw)), "\nbcc:") ||
		strings.HasPrefix(strings.ToLower(string(raw)), "bcc:") {
		t.Error("raw message contains Bcc header line")
	}
}

func TestBuildMessage_InvalidFrom(t *testing.T) {
	// Test that buildMessage rejects invalid From addresses that would result in @localhost Message-IDs
	invalidFromAddresses := []string{
		"invalid",         // no @ sign
		"user@",           // @ at end
		"",                // empty
		"@domain.com",     // no user part
		"user domain.com", // missing @
	}

	for _, from := range invalidFromAddresses {
		t.Run(from, func(t *testing.T) {
			_, err := buildMessage(
				from,
				"bob@example.com",
				"",
				"Test",
				"body",
				"<p>body</p>",
				nil,
			)
			if err == nil {
				t.Fatalf("buildMessage should fail for invalid From %q, but succeeded", from)
			}
			if !strings.Contains(err.Error(), "invalid From address") {
				t.Errorf("error should mention 'invalid From address', got: %v", err)
			}
		})
	}

	// Also test BuildMessageWithThreading and BuildReactionMessage paths
	t.Run("BuildMessageWithThreading", func(t *testing.T) {
		_, err := BuildMessageWithThreading(
			"invalid",
			"bob@example.com",
			"",
			"Test",
			"body",
			nil, // attachments
			"",  // htmlSignature
			"<msg@example.com>",
			"<ref@example.com>",
		)
		if err == nil {
			t.Error("BuildMessageWithThreading should fail for invalid From")
		}
	})

	t.Run("BuildReactionMessage", func(t *testing.T) {
		_, err := BuildReactionMessage(
			"invalid",
			"bob@example.com",
			"",
			"Re: Test",
			"👍",
			"<msg@example.com>",
			"<ref@example.com>",
		)
		if err == nil {
			t.Error("BuildReactionMessage should fail for invalid From")
		}
	})

	t.Run("BuildDraftMessage", func(t *testing.T) {
		_, err := BuildDraftMessage(
			"invalid",
			"bob@example.com",
			"",
			"",
			"Test",
			"body",
			nil,
		)
		if err == nil {
			t.Error("BuildDraftMessage should fail for invalid From")
		}
	})
}

func TestExtractAddr(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "name and angle brackets",
			input: "Alice <alice@example.com>",
			want:  "alice@example.com",
		},
		{
			name:  "bare address",
			input: "alice@example.com",
			want:  "alice@example.com",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
		{
			name:  "with leading space",
			input: "  Bob <bob@test.org>",
			want:  "bob@test.org",
		},
		{
			name:  "angle brackets no name",
			input: "<solo@domain.com>",
			want:  "solo@domain.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractAddr(tt.input)
			if got != tt.want {
				t.Errorf("extractAddr(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestExtractDomain(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		want   string
		wantOk bool
	}{
		{
			name:   "name and angle brackets",
			input:  "Simon Späti <simon@ssp.sh>",
			want:   "ssp.sh",
			wantOk: true,
		},
		{
			name:   "bare address",
			input:  "alice@example.com",
			want:   "example.com",
			wantOk: true,
		},
		{
			name:   "subdomain",
			input:  "Bob <bob@mail.company.org>",
			want:   "mail.company.org",
			wantOk: true,
		},
		{
			name:   "with leading space",
			input:  "  test@domain.net",
			want:   "domain.net",
			wantOk: true,
		},
		{
			name:   "angle brackets no name",
			input:  "<user@test.io>",
			want:   "test.io",
			wantOk: true,
		},
		{
			name:   "localhost is valid",
			input:  "user@localhost",
			want:   "localhost",
			wantOk: true,
		},
		{
			name:   "empty string fallback",
			input:  "",
			want:   "localhost",
			wantOk: false,
		},
		{
			name:   "no @ sign fallback",
			input:  "invalid",
			want:   "localhost",
			wantOk: false,
		},
		{
			name:   "@ at end fallback",
			input:  "user@",
			want:   "localhost",
			wantOk: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := extractDomain(tt.input)
			if got != tt.want {
				t.Errorf("extractDomain(%q) domain = %q, want %q", tt.input, got, tt.want)
			}
			if ok != tt.wantOk {
				t.Errorf("extractDomain(%q) ok = %v, want %v", tt.input, ok, tt.wantOk)
			}
		})
	}
}

func TestBuildDraftMessage_PlainTextOnly(t *testing.T) {
	// Test that drafts are stored as plain text only, no HTML conversion.
	// This ensures markdown formatting survives the save/load cycle.
	markdownBody := `thello there

--
**Simon Späti**
Data Engineer & Technical Author, SSP Data GmbH

Connect: [LinkedIn](https://li.ssp.sh/) | [Bluesky](https://bs.ssp.sh/) | [GitHub](https://gh.ssp.sh/)
Explore: [Website](https://ssp.sh/) | [Vault](https://vault.ssp.sh/) | [Book](https://dedp.online/) | [Services](https://ssp.sh/services)

*sent from [neomd](https://neomd.ssp.sh)*`

	raw, err := BuildDraftMessage(
		"Simon Späti <simu@sspaeti.com>",
		"sspaeti@hey.com",
		"",
		"sspaeti@hey.com",
		"test 5555",
		markdownBody,
		nil,
	)
	if err != nil {
		t.Fatalf("BuildDraftMessage: %v", err)
	}

	msg, mediaType, _ := parseMIME(t, raw)

	// Verify it's plain text, NOT multipart/alternative
	if mediaType != "text/plain" {
		t.Errorf("expected text/plain for draft, got %s", mediaType)
	}

	// Verify BCC header is present (drafts keep BCC)
	bcc := msg.Header.Get("Bcc")
	if bcc != "sspaeti@hey.com" {
		t.Errorf("Bcc header: got %q, want %q", bcc, "sspaeti@hey.com")
	}

	// Read the body and verify it matches exactly (no HTML conversion artifacts)
	body, err := io.ReadAll(msg.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	bodyStr := string(body)
	// The body is quoted-printable encoded, but for ASCII text it should be mostly readable.
	// Check for key markers that would be munged by HTML conversion:
	if !strings.Contains(bodyStr, "**Simon Sp") { // ** should be preserved, not converted to <strong>
		t.Error("markdown bold syntax (**) not preserved in draft body")
	}
	if !strings.Contains(bodyStr, "[LinkedIn]") { // markdown links should be preserved
		t.Error("markdown link syntax [] not preserved in draft body")
	}
	if !strings.Contains(bodyStr, "*sent from") { // * for italics should be preserved
		t.Error("markdown italic syntax (*) not preserved in draft body")
	}
	if strings.Contains(bodyStr, "<p>") || strings.Contains(bodyStr, "<strong>") {
		t.Error("draft body contains HTML tags - should be plain text only")
	}

	// Verify Message-ID uses sender's domain (not @neomd or @localhost)
	msgID := msg.Header.Get("Message-ID")
	if !strings.Contains(msgID, "@sspaeti.com>") {
		t.Errorf("Draft Message-ID should contain sender's domain @sspaeti.com, got: %s", msgID)
	}
	if strings.Contains(msgID, "@neomd>") || strings.Contains(msgID, "@localhost>") {
		t.Errorf("Draft Message-ID should not contain @neomd or @localhost, got: %s", msgID)
	}
}

func TestBuildDraftMessage_WithAttachment(t *testing.T) {
	dir := t.TempDir()
	attPath := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(attPath, []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}

	raw, err := BuildDraftMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"",
		"Draft with attachment",
		"body text",
		[]string{attPath},
	)
	if err != nil {
		t.Fatalf("BuildDraftMessage: %v", err)
	}

	_, mediaType, params := parseMIME(t, raw)
	if mediaType != "multipart/mixed" {
		t.Fatalf("expected multipart/mixed for draft with attachment, got %s", mediaType)
	}

	msg, _ := mail.ReadMessage(bytes.NewReader(raw))
	mr := multipart.NewReader(msg.Body, params["boundary"])

	// First part should be plain text (not multipart/alternative)
	part0, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 0: %v", err)
	}
	ct0, _, _ := mime.ParseMediaType(part0.Header.Get("Content-Type"))
	if ct0 != "text/plain" {
		t.Errorf("first part: expected text/plain, got %s", ct0)
	}

	// Second part should be the attachment
	part1, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 1: %v", err)
	}
	ct1, _, _ := mime.ParseMediaType(part1.Header.Get("Content-Type"))
	if ct1 != "text/plain" {
		t.Errorf("attachment content-type: expected text/plain, got %s", ct1)
	}

	// Verify Message-ID uses sender's domain (not @neomd or @localhost)
	msgID := msg.Header.Get("Message-ID")
	if !strings.Contains(msgID, "@example.com>") {
		t.Errorf("Draft Message-ID should contain sender's domain @example.com, got: %s", msgID)
	}
	if strings.Contains(msgID, "@neomd>") || strings.Contains(msgID, "@localhost>") {
		t.Errorf("Draft Message-ID should not contain @neomd or @localhost, got: %s", msgID)
	}
}

func TestBuildMessage_WithHTMLSignature(t *testing.T) {
	// Test that HTML signature is appended to text/html part only
	markdownBody := "Hello world!"
	htmlSig := `<table style="font-size:12px"><tr><td>John Doe</td></tr></table>`

	raw, err := BuildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"Test HTML Signature",
		markdownBody,
		nil,
		htmlSig,
	)
	if err != nil {
		t.Fatalf("BuildMessage: %v", err)
	}

	_, mediaType, params := parseMIME(t, raw)
	if mediaType != "multipart/alternative" {
		t.Fatalf("expected multipart/alternative, got %s", mediaType)
	}

	msg, _ := mail.ReadMessage(bytes.NewReader(raw))
	mr := multipart.NewReader(msg.Body, params["boundary"])

	// Read text/plain part
	part0, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 0: %v", err)
	}
	ct0, _, _ := mime.ParseMediaType(part0.Header.Get("Content-Type"))
	if ct0 != "text/plain" {
		t.Errorf("part 0: expected text/plain, got %s", ct0)
	}
	plainBody, _ := io.ReadAll(part0)
	plainStr := string(plainBody)
	if strings.Contains(plainStr, "table") || strings.Contains(plainStr, "<tr>") {
		t.Error("text/plain part contains HTML signature (should be plain text only)")
	}
	// QP encoding preserves "Hello world" as-is (all ASCII)
	if !strings.Contains(plainStr, "Hello world") {
		t.Errorf("text/plain part missing body content, got:\n%s", plainStr)
	}

	// Read text/html part
	part1, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 1: %v", err)
	}
	ct1, _, _ := mime.ParseMediaType(part1.Header.Get("Content-Type"))
	if ct1 != "text/html" {
		t.Errorf("part 1: expected text/html, got %s", ct1)
	}
	htmlBody, _ := io.ReadAll(part1)
	htmlStr := string(htmlBody)
	// Check for key parts (QP may have soft line breaks, but these strings should appear)
	if !strings.Contains(htmlStr, "Hello world") {
		t.Errorf("text/html part missing body content, got:\n%s", htmlStr)
	}
	if !strings.Contains(htmlStr, "table") || !strings.Contains(htmlStr, "John Doe") {
		t.Errorf("text/html part missing HTML signature, got:\n%s", htmlStr)
	}

	// CRITICAL: Verify the signature is placed BEFORE </body>, not after </html>
	// The signature should be inside the HTML document structure
	bodyCloseIdx := strings.Index(htmlStr, "</body>")
	htmlCloseIdx := strings.Index(htmlStr, "</html>")
	signatureIdx := strings.Index(htmlStr, "table")

	if bodyCloseIdx < 0 || htmlCloseIdx < 0 {
		t.Fatal("HTML document missing </body> or </html> tags")
	}
	if signatureIdx < 0 {
		t.Fatal("HTML signature not found in output")
	}

	// Signature must come BEFORE </body> (inside the document)
	if signatureIdx >= bodyCloseIdx {
		t.Errorf("HTML signature is placed AFTER </body> (position %d >= %d)\nThis creates malformed HTML where the signature is outside the document structure.\nFull HTML:\n%s",
			signatureIdx, bodyCloseIdx, htmlStr)
	}
	// Signature must come BEFORE </html> (obviously)
	if signatureIdx >= htmlCloseIdx {
		t.Errorf("HTML signature is placed AFTER </html> (position %d >= %d)\nFull HTML:\n%s",
			signatureIdx, htmlCloseIdx, htmlStr)
	}
}

func TestBuildMessage_WithoutHTMLSignature(t *testing.T) {
	// Passing empty htmlSignature should work fine (backward compatibility)
	raw, err := BuildMessage(
		"Alice <alice@example.com>",
		"Bob <bob@example.com>",
		"",
		"No HTML Signature",
		"plain body",
		nil,
		"", // empty HTML signature
	)
	if err != nil {
		t.Fatalf("BuildMessage: %v", err)
	}

	// Should still produce multipart/alternative with both parts
	msg, mediaType, params := parseMIME(t, raw)
	if mediaType != "multipart/alternative" {
		t.Errorf("expected multipart/alternative, got %s", mediaType)
	}

	mr := multipart.NewReader(msg.Body, params["boundary"])
	parts := readParts(t, mr)
	if len(parts) != 2 {
		t.Errorf("expected 2 parts, got %d", len(parts))
	}
}

func TestInferSMTPUseTLS(t *testing.T) {
	tests := []struct {
		name         string
		port         string
		userSTARTTLS bool
		wantTLS      bool
		description  string
	}{
		// Standard ports
		{
			name:         "standard SMTPS port 465",
			port:         "465",
			userSTARTTLS: false,
			wantTLS:      true,
			description:  "Port 465 should use implicit TLS",
		},
		{
			name:         "standard submission port 587",
			port:         "587",
			userSTARTTLS: false,
			wantTLS:      false,
			description:  "Port 587 should use STARTTLS",
		},
		// Non-standard ports (Proton Mail Bridge, etc.)
		{
			name:         "Proton Mail Bridge SMTP port 1025",
			port:         "1025",
			userSTARTTLS: false,
			wantTLS:      true,
			description:  "Non-standard port 1025 should default to TLS (user must set starttls=true if needed)",
		},
		{
			name:         "custom port 1025 with STARTTLS override",
			port:         "1025",
			userSTARTTLS: true,
			wantTLS:      false,
			description:  "User setting starttls=true should force STARTTLS on non-standard port",
		},
		// User config overrides
		{
			name:         "port 465 with STARTTLS override",
			port:         "465",
			userSTARTTLS: true,
			wantTLS:      false,
			description:  "User setting starttls=true should override port 465 default",
		},
		{
			name:         "port 587 with STARTTLS override",
			port:         "587",
			userSTARTTLS: true,
			wantTLS:      false,
			description:  "Port 587 with starttls=true should use STARTTLS (same as default)",
		},
		{
			name:         "port 587 with starttls false",
			port:         "587",
			userSTARTTLS: false,
			wantTLS:      false,
			description:  "Port 587 should use STARTTLS even when starttls=false (port takes precedence)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inferSMTPUseTLS(tt.port, tt.userSTARTTLS)
			if got != tt.wantTLS {
				t.Errorf("%s: got TLS=%v, want TLS=%v", tt.description, got, tt.wantTLS)
			}
		})
	}
}
func TestBuildReactionMessage_ThreadingHeaders(t *testing.T) {
	markdown := "👍\n\n_Simon reacted via [neomd](https://neomd.ssp.sh)_\n\n---\n\n> **John** wrote:\n>\n> Hello"
	inReplyTo := "<original@example.com>"
	references := "<first@example.com> <second@example.com>"

	raw, err := BuildReactionMessage(
		"simon@example.com",
		"john@example.com",
		"",
		"Re: Test",
		markdown,
		inReplyTo,
		references,
	)
	if err != nil {
		t.Fatalf("BuildReactionMessage: %v", err)
	}

	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}

	// Verify In-Reply-To header
	gotInReplyTo := msg.Header.Get("In-Reply-To")
	if gotInReplyTo != inReplyTo {
		t.Errorf("In-Reply-To = %q, want %q", gotInReplyTo, inReplyTo)
	}

	// Verify References header includes original references + inReplyTo
	gotReferences := msg.Header.Get("References")
	wantReferences := references + " " + inReplyTo
	if gotReferences != wantReferences {
		t.Errorf("References = %q, want %q", gotReferences, wantReferences)
	}

	// Verify multipart/alternative structure
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("ParseMediaType: %v", err)
	}
	if mediaType != "multipart/alternative" {
		t.Errorf("Content-Type = %q, want multipart/alternative", mediaType)
	}

	// Verify plain text part has no markdown syntax
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var foundPlainText, foundHTML bool
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		ct := part.Header.Get("Content-Type")
		body, _ := io.ReadAll(part)

		if strings.Contains(ct, "text/plain") {
			foundPlainText = true
			bodyStr := string(body)
			// Plain text contains markdown syntax (same as regular replies)
			if !strings.Contains(bodyStr, "_Simon reacted via [neomd]") {
				t.Errorf("text/plain missing markdown footer, got: %s", bodyStr)
			}
			// Should contain quoted reply
			if !strings.Contains(bodyStr, "> **John** wrote:") {
				t.Errorf("text/plain missing quoted reply, got: %s", bodyStr)
			}
		}
		if strings.Contains(ct, "text/html") {
			foundHTML = true
			// HTML should be rendered (not raw markdown)
			bodyStr := string(body)
			if !strings.Contains(bodyStr, "<") || !strings.Contains(bodyStr, ">") {
				t.Errorf("text/html part is not HTML: %s", bodyStr)
			}
		}
	}

	if !foundPlainText {
		t.Error("Missing text/plain part")
	}
	if !foundHTML {
		t.Error("Missing text/html part")
	}

	// Verify Message-ID uses sender's domain (not @neomd or @localhost)
	msgID := msg.Header.Get("Message-ID")
	if !strings.Contains(msgID, "@example.com>") {
		t.Errorf("Reaction Message-ID should contain sender's domain @example.com, got: %s", msgID)
	}
	if strings.Contains(msgID, "@neomd>") || strings.Contains(msgID, "@localhost>") {
		t.Errorf("Reaction Message-ID should not contain @neomd or @localhost, got: %s", msgID)
	}
}

func TestPlainTextFormatting_ReplyVsReaction(t *testing.T) {
	// Test what plain text email clients actually see for both replies and reactions

	// 1. Build a regular reply
	replyMarkdown := "Thanks for your email!\n\n---\n\n> **John** wrote:\n>\n> Can you help with [this issue](https://example.com/issue)?"
	replyRaw, err := BuildMessageWithThreading(
		"simon@example.com",
		"john@example.com",
		"",
		"Re: Help needed",
		replyMarkdown,
		nil, // no attachments
		"",  // no HTML signature
		"<original@example.com>",
		"<first@example.com>",
	)
	if err != nil {
		t.Fatalf("BuildMessageWithThreading: %v", err)
	}

	// 2. Build an emoji reaction
	reactionMarkdown := "👍\n\n_Simon reacted via [neomd](https://neomd.ssp.sh)_\n\n---\n\n> **John** wrote:\n>\n> Can you help with [this issue](https://example.com/issue)?"
	reactionRaw, err := BuildReactionMessage(
		"simon@example.com",
		"john@example.com",
		"",
		"Re: Help needed",
		reactionMarkdown,
		"<original@example.com>",
		"<first@example.com>",
	)
	if err != nil {
		t.Fatalf("BuildReactionMessage: %v", err)
	}

	// Extract text/plain parts from both
	replyPlainText := extractPlainTextPart(t, replyRaw)
	reactionPlainText := extractPlainTextPart(t, reactionRaw)

	t.Logf("=== REGULAR REPLY (text/plain part) ===\n%s\n", replyPlainText)
	t.Logf("=== EMOJI REACTION (text/plain part) ===\n%s\n", reactionPlainText)

	// Verify both contain markdown syntax (current behavior)
	if !strings.Contains(replyPlainText, "[this issue]") {
		t.Error("Regular reply text/plain part does not contain markdown link syntax")
	}
	if !strings.Contains(replyPlainText, "> **John** wrote:") {
		t.Error("Regular reply text/plain part does not contain markdown bold syntax")
	}

	if !strings.Contains(reactionPlainText, "[neomd]") {
		t.Error("Reaction text/plain part does not contain markdown link syntax")
	}
	if !strings.Contains(reactionPlainText, "_Simon reacted") {
		t.Error("Reaction text/plain part does not contain markdown italic syntax")
	}
	if !strings.Contains(reactionPlainText, "> **John** wrote:") {
		t.Error("Reaction text/plain part does not contain markdown bold syntax")
	}

	// Log findings
	t.Log("\n=== FINDINGS ===")
	t.Log("Both regular replies and emoji reactions send markdown in text/plain part.")
	t.Log("This is consistent behavior - if it's a problem for reactions, it's also a problem for replies.")
}

func extractPlainTextPart(t *testing.T, raw []byte) string {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}

	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("ParseMediaType: %v", err)
	}

	if !strings.HasPrefix(mediaType, "multipart/") {
		// Not multipart, read body directly
		body, _ := io.ReadAll(msg.Body)
		return string(body)
	}

	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		ct := part.Header.Get("Content-Type")
		if strings.Contains(ct, "text/plain") {
			body, _ := io.ReadAll(part)
			return string(body)
		}
	}
	return ""
}

// Display names that reach the builder already decoded (IMAP envelope names,
// contacts, user input) may contain non-ASCII text. RFC 5322 headers must be
// 7-bit, so the builder Q-encodes such names (RFC 2047) while leaving
// addresses, ASCII names and already-encoded words untouched.
func TestEncodeAddressNames(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"ascii passthrough is byte-identical", "Bob Smith <bob@example.com>, carol@example.org", "Bob Smith <bob@example.com>, carol@example.org"},
		{"already encoded word passes through", "=?Windows-1252?Q?Ren=E9?= <rene@example.com>", "=?Windows-1252?Q?Ren=E9?= <rene@example.com>"},
		{"empty", "", ""},
		{"non-ascii name is q-encoded", "René Müller <rene@example.com>", "=?utf-8?q?Ren=C3=A9_M=C3=BCller?= <rene@example.com>"},
		{"mixed list keeps bare address", "René Müller <rene@example.com>, plain@example.org", "=?utf-8?q?Ren=C3=A9_M=C3=BCller?= <rene@example.com>, plain@example.org"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := encodeAddressNames(c.in); got != c.want {
				t.Errorf("encodeAddressNames(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
		})
	}
	// A quoted name with a comma must survive as ONE recipient and decode back.
	got := encodeAddressNames(`"Müller, René" <rene@example.com>`)
	list, err := mail.ParseAddressList(got)
	if err != nil || len(list) != 1 {
		t.Fatalf("quoted-comma name: ParseAddressList(%q) = %v, %v; want 1 address", got, list, err)
	}
	if list[0].Name != "Müller, René" || list[0].Address != "rene@example.com" {
		t.Errorf("quoted-comma name round-trip = %+v", list[0])
	}
}

func TestBuildMessage_HeadersAre7BitWithNonASCIINames(t *testing.T) {
	raw, err := BuildMessage(
		"Zoë Example <zoe@example.org>",
		"René Müller <rene@example.com>, plain@example.net",
		"Åsa Lindqvist <asa@example.net>",
		"Grüße",
		"hello",
		nil, "",
	)
	if err != nil {
		t.Fatalf("BuildMessage: %v", err)
	}
	end := bytes.Index(raw, []byte("\r\n\r\n"))
	if end < 0 {
		t.Fatal("no header/body separator")
	}
	for i, b := range raw[:end] {
		if b >= 0x80 {
			t.Fatalf("non-ASCII byte 0x%02x at header offset %d:\n%s", b, i, raw[:end])
		}
	}
	msg, _, _ := parseMIME(t, raw)
	check := func(hdr, wantName, wantAddr string) {
		t.Helper()
		list, err := mail.ParseAddressList(msg.Header.Get(hdr))
		if err != nil {
			t.Fatalf("%s: %v (raw %q)", hdr, err, msg.Header.Get(hdr))
		}
		if list[0].Name != wantName || list[0].Address != wantAddr {
			t.Errorf("%s = %+v, want %q <%s>", hdr, list[0], wantName, wantAddr)
		}
	}
	check("From", "Zoë Example", "zoe@example.org")
	check("Cc", "Åsa Lindqvist", "asa@example.net")
	to, err := mail.ParseAddressList(msg.Header.Get("To"))
	if err != nil || len(to) != 2 {
		t.Fatalf("To: %v %v", to, err)
	}
	if to[0].Name != "René Müller" || to[1].Address != "plain@example.net" {
		t.Errorf("To = %+v", to)
	}
}

// Content-IDs must be unique per message. Every neomd message used to name
// its first inline image "img0@neomd"; a reply that quotes an earlier neomd
// mail carries that mail's <img src="cid:img0@neomd"> in the quoted history,
// so the new message's image part hijacked every quoted image.
var cidRe = regexp.MustCompile(`Content-ID: <(img0\.[0-9a-f]{8,}@[^>]+)>`)

// qpFlat undoes quoted-printable soft line breaks and =3D so header-like
// substrings (src="cid:…") can be searched in a raw message.
func qpFlat(raw []byte) string {
	return strings.ReplaceAll(strings.ReplaceAll(string(raw), "=\r\n", ""), "=3D", "=")
}

func TestBuildMessage_InlineCIDsAreUniquePerMessage(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "pixel.png")
	create1x1PNG(t, imgPath)
	htmlBody, err := render.ToHTML(fmt.Sprintf("![img](%s)", imgPath))
	if err != nil {
		t.Fatal(err)
	}
	build := func() string {
		raw, err := buildMessage("Alice <alice@example.com>", "Bob <bob@example.com>", "", "s", "p", htmlBody, nil)
		if err != nil {
			t.Fatal(err)
		}
		m := cidRe.FindSubmatch(raw)
		if m == nil {
			t.Fatalf("no per-message unique Content-ID (want img0.<hex>@domain), got:\n%s", raw)
		}
		cid := string(m[1])
		if !strings.Contains(qpFlat(raw), `src="cid:`+cid+`"`) {
			t.Errorf("HTML does not reference the image part's Content-ID %q", cid)
		}
		if strings.Contains(string(raw), "img0@neomd") {
			t.Errorf("legacy non-unique Content-ID img0@neomd still present")
		}
		return cid
	}
	if a, b := build(), build(); a == b {
		t.Errorf("two messages produced the same Content-ID %q", a)
	}
}

func TestBuildMessage_QuotedForeignCIDIsNotHijacked(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "new.png")
	create1x1PNG(t, imgPath)
	// New local image in the body plus a quoted earlier mail whose image was
	// "img0@neomd" (the legacy scheme) — the quoted ref must stay untouched
	// and must not resolve to the new part.
	htmlBody, err := render.ToHTML(fmt.Sprintf("![new](%s)\n\n> old mail\n> ![old](cid:img0@neomd)", imgPath))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := buildMessage("Alice <alice@example.com>", "Bob <bob@example.com>", "", "s", "p", htmlBody, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(qpFlat(raw), `src="cid:img0@neomd"`) {
		t.Errorf("quoted foreign cid reference was rewritten:\n%s", raw)
	}
	if strings.Contains(string(raw), "Content-ID: <img0@neomd>") {
		t.Errorf("new image part must not be named img0@neomd (would hijack the quoted image)")
	}
	if strings.Count(string(raw), "Content-ID:") != 1 {
		t.Errorf("expected exactly one image part, got:\n%s", raw)
	}
}

// plainPartOf returns the decoded text/plain alternative of a built message.
func plainPartOf(t *testing.T, raw []byte) string {
	t.Helper()
	var walk func(hdr string, body io.Reader) string
	walk = func(ct string, body io.Reader) string {
		mt, params, _ := mime.ParseMediaType(ct)
		if mt == "text/plain" {
			b, _ := io.ReadAll(body)
			return qpFlat(b)
		}
		if !strings.HasPrefix(mt, "multipart/") {
			return ""
		}
		mr := multipart.NewReader(body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				return ""
			}
			if got := walk(p.Header.Get("Content-Type"), p); got != "" {
				return got
			}
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := walk(msg.Header.Get("Content-Type"), msg.Body)
	if got == "" {
		t.Fatalf("no text/plain part found:\n%s", raw)
	}
	return got
}

func TestBuildMessage_PlainPartHasNoImagePaths(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "diagram.png")
	create1x1PNG(t, imgPath)
	raw, err := BuildMessage("Alice <alice@example.com>", "Bob <bob@example.com>", "", "s",
		"look:\n\n![](<"+imgPath+">)\n\n> quoted\n> ![old.png](cid:legacy@example)\n", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	plain := plainPartOf(t, raw)
	if strings.Contains(plain, dir) || strings.Contains(plain, "cid:") || strings.Contains(plain, "![") {
		t.Errorf("plain part leaks image paths/markdown:\n%s", plain)
	}
	for _, want := range []string{"[Image: diagram.png]", "[Image: old.png]"} {
		if !strings.Contains(plain, want) {
			t.Errorf("plain part missing %q:\n%s", want, plain)
		}
	}
	// Drafts are resumed in the editor and must keep the real path.
	draft, err := BuildDraftMessage("Alice <alice@example.com>", "bob@example.com", "", "", "s", "![](<"+imgPath+">)", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(qpFlat(draft), imgPath) {
		t.Errorf("draft lost the local image path:\n%s", draft)
	}
}

// A quoted signature logo carries its size as the markdown title; after the
// local/remote image is embedded as cid: the <img> must keep width/height so
// it does not blow up to the file's natural dimensions in the reply.
func TestBuildMessage_SizedImageKeepsWidthHeightAfterEmbedding(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "logo.png")
	create1x1PNG(t, imgPath)
	raw, err := BuildMessage("Alice <alice@example.com>", "Bob <bob@example.com>", "", "s",
		"> ![Example GmbH](<"+imgPath+`> "70x70")`, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	flat := qpFlat(raw)
	m := regexp.MustCompile(`<img src="cid:[^"]+" alt="Example GmbH" width="70" height="70">`).FindString(flat)
	if m == "" {
		t.Errorf("embedded image lost its size attributes:\n%s", flat)
	}
	if strings.Contains(flat, `title="70x70"`) {
		t.Error("size marker leaked as title attribute")
	}
}

// An unresponsive SMTP server (accepts TCP, never sends greeting/TLS reply)
// must time out instead of hanging the TUI's pre-send "Sending…" state forever.
func TestSendRaw_TimeoutOnUnresponsiveServer(t *testing.T) {
	origDial, origIO := smtpDialTimeout, smtpIOTimeout
	smtpDialTimeout = 150 * time.Millisecond
	smtpIOTimeout = 150 * time.Millisecond
	t.Cleanup(func() {
		smtpDialTimeout = origDial
		smtpIOTimeout = origIO
	})

	startBlackhole := func(t *testing.T) (host, port string) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				// Hold the connection open silently until test cleanup.
				t.Cleanup(func() { c.Close() })
			}
		}()
		h, p, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return h, p
	}

	t.Run("STARTTLS blackhole times out", func(t *testing.T) {
		host, port := startBlackhole(t)
		start := time.Now()
		err := SendRaw(Config{
			Host:     host,
			Port:     port,
			From:     "me@example.com",
			STARTTLS: true,
		}, []string{"you@example.com"}, []byte("Subject: hi\r\n\r\nhello\r\n"))
		if err == nil {
			t.Fatal("expected timeout error from silent STARTTLS server, got nil")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("STARTTLS send hung for %v, expected <=2s timeout", elapsed)
		}
	})

	t.Run("implicit TLS blackhole times out", func(t *testing.T) {
		host, port := startBlackhole(t)
		start := time.Now()
		err := SendRaw(Config{
			Host: host,
			Port: port,
			From: "me@example.com",
		}, []string{"you@example.com"}, []byte("Subject: hi\r\n\r\nhello\r\n"))
		if err == nil {
			t.Fatal("expected timeout error from silent TLS server, got nil")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("TLS send hung for %v, expected <=2s timeout", elapsed)
		}
	})
}
