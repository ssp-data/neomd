// Package editor opens an external editor ($EDITOR, defaulting to nvim)
// for composing email bodies in Markdown.
package editor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Command builds the $EDITOR invocation for args (usually the temp file).
// $EDITOR may carry arguments — Omarchy ships EDITOR="omarchy-launch-editor
// --inline", others use "code --wait" or "nvim -u ~/mail.lua" — so the value
// is split on whitespace. Values containing shell syntax (quotes, $, …) are
// handed to sh -c with the args appended, the way git runs GIT_EDITOR.
// Empty $EDITOR falls back to nvim. Stdio is wired to the terminal.
func Command(args ...string) *exec.Cmd {
	ed := strings.TrimSpace(os.Getenv("EDITOR"))
	if ed == "" {
		ed = "nvim"
	}
	var cmd *exec.Cmd
	if strings.ContainsAny(ed, "\"'\\$`|&;<>()*?[]#~") {
		cmd = exec.Command("sh", append([]string{"-c", ed + ` "$@"`, "editor"}, args...)...)
	} else {
		fields := strings.Fields(ed)
		cmd = exec.Command(fields[0], append(fields[1:], args...)...)
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd
}

// tempDir returns /tmp/neomd/, creating it if needed.
func tempDir() string {
	dir := filepath.Join(os.TempDir(), "neomd")
	os.MkdirAll(dir, 0700) //nolint
	return dir
}

var neomdHeaderRe = regexp.MustCompile(`(?i)^#\s*\[neomd:\s*([a-zA-Z]+)\s*:\s*(.*?)\s*\]$`)

// InvalidHeaderLine records a malformed or unrecognized `# [neomd:...` header
// line at the top of a compose buffer. Kept so the UI can flag it in red on
// pre-send and re-inject it verbatim when the user presses `e` to fix it.
type InvalidHeaderLine struct {
	Line   string
	Reason string
}

// ParsedHeaders is the structured result of scanning the leading `# [neomd: ...]`
// header block of a compose buffer.
type ParsedHeaders struct {
	To, CC, BCC, From, Subject string
	Body                       string
	InvalidLines               []InvalidHeaderLine
	HasAnyHeader               bool
	HasFrom                    bool
	HasTo                      bool
	HasCC                      bool
	HasBCC                     bool
	HasSubject                 bool
}

// Compose writes prelude to a temp .md file, opens $EDITOR, waits for it
// to close, reads and returns the file contents.
// The caller is responsible for suspending/resuming the bubbletea program
// around this call (via tea.ExecProcess or tea.Suspend/Resume).
func Compose(prelude string) (string, error) {
	f, err := os.CreateTemp(tempDir(), "neomd-*.md")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := f.Name()
	defer os.Remove(tmpPath)

	if _, err := f.WriteString(prelude); err != nil {
		f.Close()
		return "", fmt.Errorf("write prelude: %w", err)
	}
	f.Close()

	cmd := Command(tmpPath)
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("editor exited: %w", err)
	}

	content, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", fmt.Errorf("read composed file: %w", err)
	}
	return string(content), nil
}

// View writes content to a temp .md file and opens it with nvim -R (read-only).
// The caller is responsible for suspending/resuming the bubbletea program via
// tea.ExecProcess. Returns the command and the temp file path (caller removes it).
func View(content string) (*exec.Cmd, string, error) {
	f, err := os.CreateTemp(tempDir(), "neomd-read-*.md")
	if err != nil {
		return nil, "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := f.Name()
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return nil, "", fmt.Errorf("write file: %w", err)
	}
	f.Close()

	cmd := Command("-R", tmpPath)
	return cmd, tmpPath, nil
}

// Prelude builds the header shown at the top of a new compose buffer.
// cc, bcc, and from may be empty. If signature is non-empty it is appended
// after a blank line separator.
// From comes first (matching the pre-send screen); ParseHeaders is
// order-independent, so the order only affects what the user sees.
func Prelude(to, cc, bcc, from, subject, signature string) string {
	s := ""
	if from != "" {
		s += fmt.Sprintf("# [neomd: from: %s]\n", from)
	}
	s += fmt.Sprintf("# [neomd: to: %s]\n", to)
	if cc != "" {
		s += fmt.Sprintf("# [neomd: cc: %s]\n", cc)
	}
	if bcc != "" {
		s += fmt.Sprintf("# [neomd: bcc: %s]\n", bcc)
	}
	s += fmt.Sprintf("# [neomd: subject: %s]\n\n", subject)
	if signature != "" {
		s += "\n\n--  \n" + signature + "\n"
	}
	return s
}

// buildQuotedReply builds the quoted "wrote:" section used in replies and
// reactions. When originalDate is non-zero the attribution reads
// "wrote on 28 Sep 2026 at 13:29:"; a zero date falls back to plain "wrote:".
func buildQuotedReply(originalFrom string, originalDate time.Time, originalBody string) string {
	wrote := "wrote:"
	if !originalDate.IsZero() {
		wrote = "wrote on " + originalDate.Format("2 Jan 2006 at 15:04") + ":"
	}
	return fmt.Sprintf("---\n\n> **%s** %s\n>\n%s\n\n---\n\n",
		originalFrom, wrote, quoteLines(originalBody))
}

// ReplyPrelude builds a quote block for replies. cc and from may be empty.
func ReplyPrelude(to, cc, subject, from, originalFrom string, originalDate time.Time, originalBody string) string {
	return ReplyPreludeWithBCC(to, cc, "", subject, from, originalFrom, originalDate, originalBody)
}

// ReplyPreludeWithBCC builds a quote block for replies, including an optional
// initial bcc line (e.g. from auto_bcc) so the user can see or remove it in
// the editor.
func ReplyPreludeWithBCC(to, cc, bcc, subject, from, originalFrom string, originalDate time.Time, originalBody string) string {
	return Prelude(to, cc, bcc, from, subject, "") + buildQuotedReply(originalFrom, originalDate, originalBody)
}

// ForwardPrelude builds a quoted forward block. The To field is left empty for
// the user to fill in.
func ForwardPrelude(subject, from, originalFrom, originalDate, originalTo, originalBody string) string {
	return ForwardPreludeWithBCC("", subject, from, originalFrom, originalDate, originalTo, originalBody)
}

// ForwardPreludeWithBCC builds a quoted forward block with an optional initial
// bcc line (e.g. from auto_bcc).
func ForwardPreludeWithBCC(bcc, subject, from, originalFrom, originalDate, originalTo, originalBody string) string {
	if !strings.HasPrefix(strings.ToLower(subject), "fwd:") {
		subject = "Fwd: " + subject
	}
	s := Prelude("", "", bcc, from, subject, "")
	s += "---------- Forwarded message ----------\n"
	s += fmt.Sprintf("From: %s\n", originalFrom)
	s += fmt.Sprintf("Date: %s\n", originalDate)
	s += fmt.Sprintf("Subject: %s\n", subject)
	s += fmt.Sprintf("To: %s\n\n", originalTo)
	s += quoteLines(originalBody) + "\n"
	return s
}

// ReactionBody builds the markdown body for an emoji reaction.
// Returns markdown that will be used for both text/plain and text/html parts (same as regular replies).
// Includes the quoted original message using the same quoting logic as regular replies.
func ReactionBody(emoji, fromName, originalFrom string, originalDate time.Time, originalBody string) string {
	quoted := buildQuotedReply(originalFrom, originalDate, originalBody)
	return fmt.Sprintf("%s\n\n_%s reacted via [neomd](https://neomd.ssp.sh)_\n\n%s", emoji, fromName, quoted)
}

// ParseHeaders scans raw editor content for # [neomd: key: value] lines and
// returns the extracted to, cc, bcc, from, subject values and the remaining body
// (with header lines stripped). Any field not found is returned as "".
func ParseHeaders(raw string) (to, cc, bcc, from, subject, body string) {
	p := ParseHeadersStrict(raw)
	return p.To, p.CC, p.BCC, p.From, p.Subject, p.Body
}

// ParseHeadersStrict scans the leading header block of a compose buffer for
// `# [neomd: key: value]` lines. Scanning stops at the first body line (any
// non-blank line that is neither a neomd header attempt nor an `[attach]`
// line), so `# [neomd: ...]` examples inside quoted replies or code blocks are
// never misinterpreted as headers.
//
// Multiple `to`, `cc`, or `bcc` lines are comma-joined so duplicating a line in
// vim adds recipients instead of silently overwriting. Malformed or unknown
// `# [neomd:...` lines are recorded in InvalidLines and stripped from Body so
// they never leak into outgoing mail while remaining recoverable on re-edit.
func ParseHeadersStrict(raw string) ParsedHeaders {
	lines := splitLines(raw)
	var res ParsedHeaders
	var kept []string
	inHeader := true
	inFence := false
	var fenceChar byte
	var fenceLen int

	joinAddr := func(cur, add string) string {
		if add == "" {
			return cur
		}
		if cur == "" {
			return add
		}
		return cur + ", " + add
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if !inHeader {
			// Track fenced code blocks and skip quoted replies so examples of
			// `# [neomd: ...]` inside code or quotes stay intact in the body.
			if inFence {
				inFence = !closesMarkdownFence(trimmed, fenceChar, fenceLen)
				kept = append(kept, line)
				continue
			}
			if c, n, ok := markdownFenceStart(trimmed); ok {
				inFence, fenceChar, fenceLen = true, c, n
				kept = append(kept, line)
				continue
			}
			if !strings.HasPrefix(trimmed, ">") && isNeomdHeaderAttempt(trimmed) {
				res.InvalidLines = append(res.InvalidLines, InvalidHeaderLine{
					Line:   trimmed,
					Reason: "header must be at the top of the file (move above the body)",
				})
				continue
			}
			kept = append(kept, line)
			continue
		}
		if trimmed == "" {
			kept = append(kept, line)
			continue
		}
		if strings.HasPrefix(trimmed, "# [attach] ") || strings.HasPrefix(trimmed, "[attach] ") {
			kept = append(kept, line)
			continue
		}
		if isNeomdHeaderAttempt(trimmed) {
			if m := neomdHeaderRe.FindStringSubmatch(trimmed); m != nil {
				key := strings.ToLower(m[1])
				val := strings.TrimSpace(m[2])
				switch key {
				case "to":
					res.To = joinAddr(res.To, val)
					res.HasTo = true
					res.HasAnyHeader = true
				case "cc":
					res.CC = joinAddr(res.CC, val)
					res.HasCC = true
					res.HasAnyHeader = true
				case "bcc":
					res.BCC = joinAddr(res.BCC, val)
					res.HasBCC = true
					res.HasAnyHeader = true
				case "from":
					if res.HasFrom && res.From != "" && val != "" {
						res.InvalidLines = append(res.InvalidLines, InvalidHeaderLine{
							Line:   trimmed,
							Reason: "duplicate from header",
						})
					} else {
						res.From = val
						res.HasFrom = true
						res.HasAnyHeader = true
					}
				case "subject":
					if res.HasSubject && res.Subject != "" && val != "" {
						res.InvalidLines = append(res.InvalidLines, InvalidHeaderLine{
							Line:   trimmed,
							Reason: "duplicate subject header",
						})
					} else {
						res.Subject = val
						res.HasSubject = true
						res.HasAnyHeader = true
					}
				default:
					res.InvalidLines = append(res.InvalidLines, InvalidHeaderLine{
						Line:   trimmed,
						Reason: fmt.Sprintf("unknown header %q (expected from, to, cc, bcc, or subject)", key),
					})
				}
				continue
			}
			reason := "malformed header (expected # [neomd: key: value])"
			if !strings.HasSuffix(trimmed, "]") {
				reason = "malformed header: missing closing ']'"
			}
			res.InvalidLines = append(res.InvalidLines, InvalidHeaderLine{
				Line:   trimmed,
				Reason: reason,
			})
			continue
		}
		// First body line: it may itself open a fenced code block.
		inHeader = false
		if c, n, ok := markdownFenceStart(trimmed); ok {
			inFence, fenceChar, fenceLen = true, c, n
		}
		kept = append(kept, line)
	}
	res.Body = strings.Join(kept, "\n")
	return res
}

// isNeomdHeaderAttempt reports whether a trimmed line in the leading header
// block looks like an attempted `# [neomd: ...]` header (including common typos
// like missing space after `#` or missing colon after `neomd`).
func isNeomdHeaderAttempt(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "#") {
		return false
	}
	rest := strings.TrimLeft(trimmed[1:], " \t")
	low := strings.ToLower(rest)
	return strings.HasPrefix(low, "[neomd:") || strings.HasPrefix(low, "[neomd ") || low == "[neomd]"
}

// markdownFenceStart reports the fence character and length when a trimmed line
// opens a fenced code block: at least three backticks or tildes. A backtick
// fence cannot have another backtick later on the line; that is inline code.
func markdownFenceStart(trimmed string) (byte, int, bool) {
	if trimmed == "" || (trimmed[0] != '`' && trimmed[0] != '~') {
		return 0, 0, false
	}
	c := trimmed[0]
	n := fenceRun(trimmed, c)
	if n < 3 || (c == '`' && strings.IndexByte(trimmed[n:], c) >= 0) {
		return 0, 0, false
	}
	return c, n, true
}

// closesMarkdownFence reports whether a trimmed line closes an open fence: only
// the fence character, at least as many as in the opening fence.
func closesMarkdownFence(trimmed string, c byte, minLen int) bool {
	n := fenceRun(trimmed, c)
	return n >= minLen && n == len(trimmed)
}

// fenceRun counts the leading c characters in s.
func fenceRun(s string, c byte) int {
	n := 0
	for n < len(s) && s[n] == c {
		n++
	}
	return n
}

func quoteLines(body string) string {
	lines := ""
	for _, line := range splitLines(body) {
		lines += "> " + line + "\n"
	}
	return lines
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i, c := range s {
		if c == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
