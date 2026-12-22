package ui

import (
	"fmt"
	"net/mail"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/sspaeti/neomd/internal/editor"
)

// presendValidation holds per-field header/address validation errors for the
// pre-send review screen. Any non-empty error blocks sending and send-later
// until the user fixes it (via `e` in $EDITOR, `ctrl+b` for Cc/Bcc, or
// `ctrl+f` for From).
type presendValidation struct {
	FromErr    string
	ToErr      string
	CCErr      string
	BCCErr     string
	HeaderErrs []string
}

func (v presendValidation) HasErrors() bool {
	return v.FromErr != "" || v.ToErr != "" || v.CCErr != "" || v.BCCErr != "" || len(v.HeaderErrs) > 0
}

// Summary returns a concise single-line summary of the validation problems for
// the status bar.
func (v presendValidation) Summary() string {
	var parts []string
	if len(v.HeaderErrs) > 0 {
		parts = append(parts, v.HeaderErrs[0])
	}
	if v.FromErr != "" {
		parts = append(parts, "From: "+v.FromErr)
	}
	if v.ToErr != "" {
		parts = append(parts, "To: "+v.ToErr)
	}
	if v.CCErr != "" {
		parts = append(parts, "Cc: "+v.CCErr)
	}
	if v.BCCErr != "" {
		parts = append(parts, "Bcc: "+v.BCCErr)
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return fmt.Sprintf("%s (+%d more)", parts[0], len(parts)-1)
}

// validatePendingSend checks headers and recipient addresses on ps.
func (m Model) validatePendingSend(ps *pendingSendData) presendValidation {
	var v presendValidation
	if ps == nil {
		return v
	}
	for _, inv := range ps.invalidHeaders {
		v.HeaderErrs = append(v.HeaderErrs, fmt.Sprintf("%s — %s", inv.Line, inv.Reason))
	}
	if ps.invalidFrom != "" {
		v.FromErr = "not a configured account or [[senders]] alias (press ctrl+f to cycle, or e to edit)"
	}
	v.ToErr = validateAddressField("To", ps.to, true)
	v.CCErr = validateAddressField("Cc", ps.cc, false)
	v.BCCErr = validateAddressField("Bcc", ps.bcc, false)
	return v
}

// validateAddressField validates a comma-separated recipient field (To/Cc/Bcc).
// Accepts bare addresses ("a@b.com"), display-name forms ("Name <a@b.com>",
// including unquoted dots/umlauts like "Dr. Müller <m@b.ch>"), and quoted
// display names containing commas ("\"Späti, Simon\" <s@ssp.sh>").
func validateAddressField(fieldName, value string, required bool) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		if required {
			return "recipient is required"
		}
		return ""
	}
	entries, quoteErr := splitAddressEntries(trimmed)
	if quoteErr != "" {
		return quoteErr
	}
	validCount := 0
	for _, rawEntry := range entries {
		entry := strings.TrimSpace(rawEntry)
		if entry == "" {
			continue
		}
		if errMsg := validateSingleAddress(entry); errMsg != "" {
			return errMsg
		}
		validCount++
	}
	if validCount == 0 {
		if required {
			return "recipient is required"
		}
		return fmt.Sprintf("invalid %s: %q", fieldName, trimmed)
	}
	return ""
}

// splitAddressEntries splits a comma-separated list while ignoring commas
// inside double quotes (e.g. `"Späti, Simon" <s@ssp.sh>`).
func splitAddressEntries(s string) ([]string, string) {
	var out []string
	var cur strings.Builder
	inQuotes := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && inQuotes {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if ch == '"' {
			inQuotes = !inQuotes
			cur.WriteByte(ch)
			continue
		}
		if ch == ',' && !inQuotes {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if inQuotes {
		return nil, fmt.Sprintf("unclosed quote in %q", s)
	}
	out = append(out, cur.String())
	return out, ""
}

// validateSingleAddress validates one recipient entry ("addr@domain" or
// "Display Name <addr@domain>").
func validateSingleAddress(entry string) string {
	for i := 0; i < len(entry); i++ {
		if entry[i] < 0x20 || entry[i] == 0x7f {
			return fmt.Sprintf("invalid address %q (contains control characters)", entry)
		}
	}

	var addr string
	lt := strings.IndexByte(entry, '<')
	gt := strings.IndexByte(entry, '>')
	if lt >= 0 || gt >= 0 {
		if lt < 0 || gt <= lt {
			return fmt.Sprintf("invalid address %q (unmatched angle brackets)", entry)
		}
		if strings.IndexByte(entry[lt+1:], '<') >= 0 || strings.IndexByte(entry[gt+1:], '>') >= 0 {
			return fmt.Sprintf("invalid address %q (unexpected angle brackets)", entry)
		}
		if strings.TrimSpace(entry[gt+1:]) != "" {
			return fmt.Sprintf("invalid address %q (unexpected text after '>')", entry)
		}
		addr = strings.TrimSpace(entry[lt+1 : gt])
	} else {
		addr = entry
		if strings.ContainsAny(addr, " \t") {
			return fmt.Sprintf("invalid address %q (missing '@' or comma between addresses)", entry)
		}
	}

	if !isValidBareEmail(addr) {
		return fmt.Sprintf("invalid address %q", entry)
	}
	return ""
}

// isValidBareEmail checks that addr is a single RFC 5322 email address with a
// non-empty local part and a dotted domain (e.g. "user@example.com").
func isValidBareEmail(addr string) bool {
	if addr == "" || strings.ContainsAny(addr, " \t\r\n<>") {
		return false
	}
	at := strings.IndexByte(addr, '@')
	if at <= 0 || at != strings.LastIndexByte(addr, '@') || at == len(addr)-1 {
		return false
	}
	domain := addr[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	parsed, err := mail.ParseAddress("<" + addr + ">")
	if err != nil || parsed.Address != addr {
		return false
	}
	return true
}

// parseEditorDone converts saved editor content into an editorDoneMsg using
// strict header parsing. When fallbackIfNoHeaders is true (used only for AI
// handoff, where an external tool might strip frontmatter), a file with zero
// `# [neomd:...` lines preserves the previous headers; otherwise the editor
// buffer is the source of truth so deleting cc/bcc genuinely clears them.
func parseEditorDone(raw string, fallbackIfNoHeaders bool, fallbackTo, fallbackCC, fallbackBCC, fallbackFrom, fallbackSubject string) editorDoneMsg {
	p := editor.ParseHeadersStrict(raw)
	if fallbackIfNoHeaders && !p.HasAnyHeader && len(p.InvalidLines) == 0 {
		return editorDoneMsg{
			to:      fallbackTo,
			cc:      fallbackCC,
			bcc:     fallbackBCC,
			from:    fallbackFrom,
			subject: fallbackSubject,
			body:    raw,
		}
	}
	return editorDoneMsg{
		to:             p.To,
		cc:             p.CC,
		bcc:            p.BCC,
		from:           p.From,
		subject:        p.Subject,
		body:           raw,
		invalidHeaders: p.InvalidLines,
	}
}

// injectInvalidHeadersIntoPrelude re-inserts any malformed `# [neomd:...`
// lines right under the valid header block (before `# [attach]` and the blank
// line separator) when re-opening the editor so the user can see and fix them.
func injectInvalidHeadersIntoPrelude(prelude string, invalid []editor.InvalidHeaderLine) string {
	if len(invalid) == 0 {
		return prelude
	}
	idx := strings.Index(prelude, "\n\n")
	if idx < 0 {
		return prelude
	}
	var b strings.Builder
	for _, inv := range invalid {
		b.WriteString(inv.Line)
		b.WriteString("\n")
	}
	return prelude[:idx+1] + b.String() + prelude[idx+1:]
}

// formatPresendStatus cleans up multi-line SMTP error text (including escaped
// `\n` from Go's net/textproto errors) and wraps it cleanly to the terminal
// width (capped at 100 columns for readability on wide terminals).
func formatPresendStatus(msg string, isErr bool, termWidth int) string {
	cleaned := strings.ReplaceAll(msg, `\n`, " ")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	prefix := "  "
	st := styleStatus
	if isErr {
		prefix = "  ✗ "
		st = styleError
	}
	w := termWidth - 2
	if w <= 0 || w > 100 {
		if termWidth > 0 && termWidth-2 < 100 {
			w = termWidth - 2
		} else {
			w = 100
		}
	}
	if w < 20 {
		w = 20
	}
	return lipgloss.NewStyle().Inherit(st).Width(w).Render(prefix + cleaned)
}
