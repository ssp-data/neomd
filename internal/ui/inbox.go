package ui

import (
	"fmt"
	"io"
	"strings"
	"time"

	"unicode"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
	"github.com/sspaeti/neomd/internal/imap"
)

// emailItem wraps imap.Email to satisfy bubbles/list.Item.
type emailItem struct {
	email        imap.Email
	index        int       // position in list (1-based)
	marked       bool      // selected for batch operation
	displaySubj  string    // rendered subject (may include folder prefix in temporary views)
	threadPrefix string    // tree chars e.g. "┌─>" for threaded display
	hasSpyPixel  bool      // tracking pixels were detected when body was loaded
	merge        *mergeRow // non-nil: collapsed user-merged group; email is its newest member
	group        string    // ToScreen recipient group key ("" outside the grouped view)
}

func (e emailItem) FilterValue() string { return e.email.From + " " + e.email.Subject }

func (e emailItem) Title() string       { return e.email.Subject }
func (e emailItem) Description() string { return e.email.From }

// emailDelegate is a custom list.ItemDelegate that renders one email per row.
type emailDelegate struct {
	sentFolder  string // when active folder matches, show To instead of From
	draftFolder string // when active folder matches, show To instead of From
}

func (d emailDelegate) Height() int                             { return 1 }
func (d emailDelegate) Spacing() int                            { return 0 }
func (d emailDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

// Column widths
const (
	colNumWidth    = 4 // "  1 "
	colFlagWidth   = 2 // "N " or "  "
	colReplyWidth  = 1 // "·" or " "
	colThreadWidth = 2 // "│ " or "╰ " or "  "
	colDateWidth   = 7 // "Feb 03 "
	colAttachWidth = 2 // "@ " or "  "
	colSpyWidth    = 2 // "°" or "  " — spy pixel indicator
	colSizeWidth   = 7 // "(38.2K)"
)

func (d emailDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	if g, ok := item.(groupHeaderItem); ok {
		renderGroupHeader(w, m, index, g)
		return
	}
	e, ok := item.(emailItem)
	if !ok {
		return
	}

	isSelected := index == m.Index()
	unread := !e.email.Seen
	answered := e.email.Answered
	if e.merge != nil {
		unread, answered = false, false
		for _, mem := range e.merge.members {
			unread = unread || !mem.Seen
			answered = answered || mem.Answered
		}
	}

	width := m.Width()
	if width <= 0 {
		width = 80
	}

	// Fixed columns
	num := fmt.Sprintf("%3d ", e.index)
	// Flag column: mark takes priority; show unread alongside mark
	flag := "  "
	switch {
	case e.marked && unread:
		flag = "*N"
	case e.marked:
		flag = "* "
	case unread:
		flag = "N "
	}
	// Reply indicator
	replyStr := " "
	if answered {
		replyStr = "·"
	}
	// Thread connector column
	threadStr := "  "
	if e.merge != nil {
		threadStr = "≡ "
	} else if e.threadPrefix != "" {
		threadStr = e.threadPrefix + " "
	}
	dateStr := fmtDate(e.email.Date) + " "
	attachStr := "  "
	if e.email.HasAttachment {
		attachStr = "@ "
	}
	spyStr := "  "
	if e.hasSpyPixel {
		spyStr = "° "
	}
	sizeStr := fmtSize(e.email.Size)

	fixed := colNumWidth + colFlagWidth + colReplyWidth + colThreadWidth + colDateWidth + colAttachWidth + colSpyWidth + colSizeWidth + 2 // 2 spaces padding
	fromMax := 20

	sender := e.email.From
	if d.sentFolder != "" && e.email.Folder == d.sentFolder {
		sender = "→ " + e.email.To // show recipient in Sent
	} else if d.draftFolder != "" && e.email.Folder == d.draftFolder {
		sender = "→ " + e.email.To // show recipient in Drafts
	}
	from := truncate(displaySafe(cleanFrom(sender)), fromMax)
	subjectText := e.email.Subject
	if e.displaySubj != "" {
		subjectText = e.displaySubj
	}
	if e.merge != nil {
		subjectText = fmt.Sprintf("%s (%d)", e.merge.title, len(e.merge.members))
	}
	subjectText = sendLaterPrefix(e.email) + subjectText

	// subjectMax := width - fixed - fromMax - 2 is the original calculation;
	// with tags it goes through calculateSubjectMaxWithTags, which also picks
	// the chip set and subject variant that fit (see its comment).
	subjectMax, subjectText, chipKws := calculateSubjectMaxWithTags(width, fixed, fromMax, subjectText, e.email.Keywords, e.merge != nil)
	// A private note (space n) shows its first line after the subject, muted
	// with a ✎ marker, inside the subject budget (at most half of it): the
	// row stays one line high. Merged rows have no single note.
	noteStr, noteW := "", 0
	if e.merge == nil {
		noteStr, noteW = noteRowSnippet(e.email.MessageID, subjectMax)
	}
	subjectMax -= noteW
	subject := truncate(displaySafe(subjectText), subjectMax)

	if isSelected {
		// Chips keep their reverse-video style on the selected row (they must
		// stay readable), so the row is composed in three segments.
		head := num + flag + replyStr + threadStr + dateStr + attachStr + spyStr +
			padRight(from, fromMax) + "  "
		tail := padRight(subject, subjectMax) + padRight(noteStr, noteW) + "  " + sizeStr
		fmt.Fprint(w, styleSelected.Render(head)+tagChipsStyled(chipKws)+styleSelected.Render(tail))
		return
	}

	// Colorise each column separately
	numS := lipgloss.NewStyle().Foreground(colorNumber).Render(num)
	var flagS string
	switch {
	case e.marked:
		flagS = lipgloss.NewStyle().Foreground(colorDateCol).Bold(true).Render(flag)
	case unread:
		flagS = lipgloss.NewStyle().Foreground(colorAuthorUnread).Bold(true).Render(flag)
	default:
		flagS = lipgloss.NewStyle().Foreground(colorMuted).Render(flag)
	}
	replyS := lipgloss.NewStyle().Foreground(colorMuted).Render(replyStr)
	if answered {
		replyS = lipgloss.NewStyle().Foreground(colorPrimary).Render(replyStr)
	}
	threadS := lipgloss.NewStyle().Foreground(colorBorder).Render(threadStr)
	dateS := lipgloss.NewStyle().Foreground(colorDateCol).Render(dateStr)
	attachS := lipgloss.NewStyle().Foreground(colorDateCol).Render(attachStr)
	spyS := lipgloss.NewStyle().Foreground(colorMuted).Render(spyStr)
	if e.hasSpyPixel {
		spyS = lipgloss.NewStyle().Foreground(lipgloss.Color("208")).Render(spyStr) // orange warning
	}

	fromStyle := lipgloss.NewStyle().Foreground(colorAuthorRead)
	subStyle := lipgloss.NewStyle().Foreground(colorSubjectRead)
	if unread {
		fromStyle = lipgloss.NewStyle().Foreground(colorAuthorUnread).Bold(true)
		subStyle = lipgloss.NewStyle().Foreground(colorSubjectUnread).Bold(true)
	}
	fromS := fromStyle.Render(padRight(from, fromMax))
	subS := subStyle.Render(padRight(subject, subjectMax))
	sizeS := lipgloss.NewStyle().Foreground(colorSizeCol).Render(sizeStr)

	noteS := ""
	if noteW > 0 {
		noteS = noteStyle().Render(padRight(noteStr, noteW))
	}

	fmt.Fprint(w, numS+flagS+replyS+threadS+dateS+attachS+spyS+fromS+"  "+tagChipsStyled(chipKws)+subS+noteS+"  "+sizeS)
}

// cleanFrom strips the <addr> part when a display name is present.
func cleanFrom(from string) string {
	if i := strings.Index(from, " <"); i > 0 {
		return from[:i]
	}
	return from
}

// fmtSize formats a byte count into a compact "(38.2K)" string like neomutt.
func fmtSize(b uint32) string {
	switch {
	case b == 0:
		return "       "
	case b < 1024:
		return fmt.Sprintf("(%4dB)", b)
	case b < 1024*1024:
		return fmt.Sprintf("(%4.0fK)", float64(b)/1024)
	default:
		return fmt.Sprintf("(%4.1fM)", float64(b)/(1024*1024))
	}
}

// fmtDateFull returns a date+time string for the reader header (always
// includes the clock time, unlike fmtDate which is compact for list rows).
func fmtDateFull(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.Local()
	if t.Year() == time.Now().Year() {
		return t.Format("Jan 02, 15:04")
	}
	return t.Format("Jan 02 2006, 15:04")
}

func fmtDate(t time.Time) string {
	if t.IsZero() {
		return "      "
	}
	t = t.Local()
	now := time.Now()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04 ")
	}
	if t.Year() == now.Year() {
		return t.Format("Jan 02")
	}
	return t.Format("Jan 06")
}

// sendLaterPrefix returns the display-only "[send-later …]" marker for
// messages queued by the send-later feature (identified by their
// X-Neomd-Send-At header). The stored subject is never mutated — it is what
// gets delivered — so regular GTD mail sharing the Scheduled folder stays
// visually distinct without any wire change.
func sendLaterPrefix(e imap.Email) string {
	if e.SendAt.IsZero() {
		return ""
	}
	return "[send-later " + e.SendAt.Local().Format("Jan 2 15:04") + "] "
}

// displaySafe collapses every run of characters from scripts whose
// terminal-cell-width is unpredictable (Bengali, Arabic, Thai, emoji,
// combining marks, variation selectors …) into a single '·' placeholder.
// Latin-derived scripts, common punctuation, and CJK (Hangul, Han, kana)
// pass through unchanged — terminals and runewidth agree those are exactly
// 2 cells per character, so the row width stays controllable.
//
// Why so blunt for the unsafe runs: terminal emulators and width libraries
// disagree on how many cells a Bengali / Devanagari / Thai grapheme cluster
// occupies (see the "Grapheme Clusters and Terminal Emulators" write-up
// and lipgloss #562). Anything we measure with runewidth/uniseg can render
// wider in foot or kitty, overflowing the row and making the bubbles list
// lose its top when the cursor moves. Replacing the unpredictable runs
// with a single 1-cell character gives every row a width we can actually
// control, at the cost of not showing the original glyphs in the list.
// The reader view applies the same transform to the subject line so the
// rounded-border header box stays aligned.
func displaySafe(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inMarker := false
	for _, r := range s {
		// Zero-width chars (combining marks, variation selectors, format chars)
		// are silently dropped — keeps "werden︅" rendering as "werden" instead
		// of "werden·". Doesn't reset inMarker so they also don't visually
		// re-open a placeholder inside an already-collapsed unsafe run.
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if safeForDisplay(r) {
			b.WriteRune(r)
			inMarker = false
			continue
		}
		if !inMarker {
			b.WriteRune('·')
			inMarker = true
		}
	}
	return b.String()
}

// safeForDisplay reports whether r is safe to render directly in a width-
// constrained TUI column. Latin scripts, Greek, Cyrillic, common
// punctuation, and CJK (Hangul, Han, kana — uniformly East Asian Wide,
// 2 cells) are safe; complex scripts (Bengali, Devanagari, Thai, Arabic),
// emoji, combining marks and variation selectors are not.
func safeForDisplay(r rune) bool {
	switch {
	case r == '\t' || r == '\n' || r == '\r':
		return true
	case r < 0x20 || r == 0x7F:
		return false
	case r < 0x80:
		return true
	case r >= 0xA0 && r <= 0x024F:
		// Latin-1 Supplement + Latin Extended A/B (umlauts, ß, accented letters)
		return true
	case r >= 0x1E00 && r <= 0x1EFF:
		// Latin Extended Additional
		return true
	case r >= 0x0370 && r <= 0x03FF:
		// Greek
		return true
	case r >= 0x0400 && r <= 0x04FF:
		// Cyrillic
		return true
	case r >= 0x2010 && r <= 0x205E:
		// General punctuation (en/em dash, quotes, ellipsis, …)
		return true
	case r >= 0x20A0 && r <= 0x20CF:
		// Currency symbols
		return true
	case r >= 0x1100 && r <= 0x11FF:
		// Hangul Jamo
		return true
	case r >= 0x3000 && r <= 0x303F:
		// CJK Symbols and Punctuation
		return true
	case r >= 0x3040 && r <= 0x309F:
		// Hiragana
		return true
	case r >= 0x30A0 && r <= 0x30FF:
		// Katakana
		return true
	case r >= 0x3130 && r <= 0x318F:
		// Hangul Compatibility Jamo
		return true
	case r >= 0x3400 && r <= 0x4DBF:
		// CJK Unified Ideographs Extension A
		return true
	case r >= 0x4E00 && r <= 0x9FFF:
		// CJK Unified Ideographs
		return true
	case r >= 0xA960 && r <= 0xA97F:
		// Hangul Jamo Extended-A
		return true
	case r >= 0xAC00 && r <= 0xD7A3:
		// Hangul Syllables
		return true
	case r >= 0xD7B0 && r <= 0xD7FF:
		// Hangul Jamo Extended-B
		return true
	case r >= 0xF900 && r <= 0xFAFF:
		// CJK Compatibility Ideographs
		return true
	case r >= 0xFF00 && r <= 0xFFEF:
		// Halfwidth and Fullwidth Forms
		return true
	}
	return false
}

// truncate shortens s to fit within max terminal cells, appending "…" when
// truncated. Assumes the caller has passed s through displaySafe so every
// rune has predictable cell width.
func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return ""
	}
	return runewidth.Truncate(s, max, "…")
}

// padRight right-pads s with spaces so its display width equals w cells.
// Assumes s has been passed through displaySafe.
func padRight(s string, w int) string {
	pad := w - runewidth.StringWidth(s)
	if pad <= 0 {
		return s
	}
	return s + strings.Repeat(" ", pad)
}

// newInboxList creates a bubbles/list configured for the email inbox.
// sentFolder/draftFolder are IMAP folder names — used to show To instead of From.
func newInboxList(width, height int, sentFolder, draftFolder string) list.Model {
	l := list.New(nil, emailDelegate{sentFolder: sentFolder, draftFolder: draftFolder}, width, height)
	l.SetShowTitle(false)
	l.SetShowStatusBar(false)
	l.SetShowHelp(false)
	l.SetFilteringEnabled(false) // we manage filtering ourselves (filterText in Model)
	l.DisableQuitKeybindings()
	l.Styles.NoItems = styleStatus
	return l
}

// applyListKeymap wires the resolved Keymap into the bubbles list widget —
// the movement keys (j/k, d/u, pgup/pgdn) are the list's own keymap, not
// part of neomutd's dispatch, so rebinding them means telling the widget
// which keys it should treat as its movement bindings. Nil Keymap is a
// no-op: hand-built test models keep the bubbles defaults, which is what
// the bindings were before the [keys] block existed.
//
// Ghost policy (route a): GoToStart ("g") and GoToEnd ("G") are DISABLED —
// "g" is the goto-chord prefix and "G" is the inbox dispatch, so the
// bubbles defaults could never fire and would resurrect stale keys if the
// user rebound those actions. PrevPage/NextPage are re-bound to pgup/pgdn
// explicitly: the bubbles defaults ("b"/"f") were latent fallthrough
// bindings that contradicted the config ("f" is forward).
func applyListKeymap(l *list.Model, km *Keymap) {
	if km == nil {
		return
	}
	// The list widget only owns the line movement: half-page and more are
	// intercepted by the inbox dispatch (actPageDown/Up), so they never
	// reach the list's key handler.
	l.KeyMap.CursorUp.SetKeys(km.KeysFor(CtxInbox, "move_up")...)
	l.KeyMap.CursorDown.SetKeys(km.KeysFor(CtxInbox, "move_down")...)
	l.KeyMap.PrevPage.SetKeys("pgup")
	l.KeyMap.NextPage.SetKeys("pgdn")
	l.KeyMap.GoToStart.SetEnabled(false)
	l.KeyMap.GoToEnd.SetEnabled(false)
}

// setEmails replaces the list contents, preserving marked state.
// It threads emails before display — grouped conversations appear together
// with tree-drawing prefixes (┌─>) on reply rows.
// Sorting respects the user's chosen sortField and sortReverse preferences.
// spyPixelKey returns a unique cache key for spy pixel tracking across folders.
func spyPixelKey(folder string, uid uint32) string {
	return folder + "\x00" + fmt.Sprintf("%d", uid)
}

func setEmails(l *list.Model, emails []imap.Email, marked map[uint32]bool, spyPixels map[string]bool, prefixFolders bool, sortField string, sortReverse bool, disableThreading bool, titleOf func(string) (string, bool)) tea.Cmd {
	var threaded []threadedEmail
	if disableThreading {
		threaded = flatEmails(emails, sortField, sortReverse)
	} else {
		threaded = threadEmails(emails, sortField, sortReverse)
	}
	threaded = collapseMerges(threaded, titleOf, sortField, sortReverse)
	return l.SetItems(appendEmailItems(nil, threaded, 1, "", marked, spyPixels, prefixFolders))
}

// appendEmailItems appends one emailItem per threaded row to items, numbering
// them from firstIndex and tagging them with group ("" outside the grouped
// ToScreen view).
func appendEmailItems(items []list.Item, threaded []threadedEmail, firstIndex int, group string, marked map[uint32]bool, spyPixels map[string]bool, prefixFolders bool) []list.Item {
	for i, te := range threaded {
		displaySubj := te.email.Subject
		if prefixFolders {
			displaySubj = "[" + te.email.Folder + "] " + displaySubj
		}
		isMarked := marked[te.email.UID]
		if te.merge != nil {
			// A collapsed row counts as marked only when every member is.
			isMarked = len(te.merge.members) > 0
			for _, mem := range te.merge.members {
				isMarked = isMarked && marked[mem.UID]
			}
		}
		items = append(items, emailItem{
			email:        te.email,
			index:        firstIndex + i,
			marked:       isMarked,
			displaySubj:  displaySubj,
			threadPrefix: te.threadPrefix,
			hasSpyPixel:  spyPixels[spyPixelKey(te.email.Folder, te.email.UID)],
			merge:        te.merge,
			group:        group,
		})
	}
	return items
}

// groupHeaderItem is the section row of a ToScreen recipient group. It is
// not an emailItem, so selectedEmail/selectedItem return nothing for it and
// no email action can hit it.
type groupHeaderItem struct {
	key       string
	count     int
	collapsed bool
}

func (g groupHeaderItem) FilterValue() string { return "" }

// setGroupedEmails fills the list with recipient groups: a header row per
// group, followed by its threaded email rows unless the group is collapsed.
// Email numbering counts email rows only, across all groups.
func setGroupedEmails(l *list.Model, groups []recipientGroup, collapsed map[string]bool, marked map[uint32]bool, spyPixels map[string]bool, sortField string, sortReverse bool, titleOf func(string) (string, bool)) tea.Cmd {
	var items []list.Item
	next := 1
	for _, g := range groups {
		isCollapsed := collapsed[g.Key]
		items = append(items, groupHeaderItem{key: g.Key, count: len(g.Emails), collapsed: isCollapsed})
		if isCollapsed {
			continue
		}
		threaded := collapseMerges(threadEmails(g.Emails, sortField, sortReverse), titleOf, sortField, sortReverse)
		items = appendEmailItems(items, threaded, next, g.Key, marked, spyPixels, false)
		next += len(threaded)
	}
	return l.SetItems(items)
}

// renderGroupHeader draws "▾ key (n)" (▸ when collapsed).
func renderGroupHeader(w io.Writer, m list.Model, index int, g groupHeaderItem) {
	arrow := "▾"
	if g.collapsed {
		arrow = "▸"
	}
	width := m.Width()
	if width <= 0 {
		width = 80
	}
	text := truncate(fmt.Sprintf("%s %s (%d)", arrow, displaySafe(g.key), g.count), width)
	if index == m.Index() {
		fmt.Fprint(w, styleSelected.Render(padRight(text, width)))
		return
	}
	fmt.Fprint(w, lipgloss.NewStyle().Foreground(colorPrimary).Bold(true).Render(text))
}

// selectedEmail returns the currently highlighted email, or nil.
func selectedEmail(l list.Model) *imap.Email {
	item, ok := l.SelectedItem().(emailItem)
	if !ok {
		return nil
	}
	e := item.email
	return &e
}

// selectedItem returns the highlighted list item (with merge info), or false.
func selectedItem(l list.Model) (emailItem, bool) {
	item, ok := l.SelectedItem().(emailItem)
	return item, ok
}

// calculateSubjectMaxWithTags returns the subject budget for one inbox row
// plus the chip set and subject text variant that fit it. Without tags
// (feature off, no chips on this row, or a collapsed merge row) it is a
// drop-in for the original calculation: width - fixed - fromMax - 2 with the
// 8-cell floor. With chips, their width is subtracted from that budget, and
// when the remainder gets tight the variants degrade in order: all chips →
// first chip only with a "…" subject → no chips (original behaviour). The
// 8-cell floor applies to chip-less results only — with chips the budget is
// exact, and re-flooding it would overflow the terminal width.
func calculateSubjectMaxWithTags(width, fixed, fromMax int, subject string, keywords []string, isMerge bool) (int, string, []tagChip) {
	avail := width - fixed - fromMax - 2
	original := func() (int, string, []tagChip) {
		max := avail
		if max < 8 {
			max = 8
		}
		return max, subject, nil
	}

	chips := tagChipKeywords(keywords) // nil while tagging is off / no known tags
	if isMerge || len(chips) == 0 {
		return original()
	}
	chipW := tagChipsWidth(chips)
	if avail-chipW >= 8 {
		return avail - chipW, subject, chips
	}
	first := chips[:1]
	if fw := tagChipsWidth(first); avail-fw >= 1 {
		return avail - fw, "…", first
	}
	return original()
}
