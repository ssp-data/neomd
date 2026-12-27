package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sspaeti/neomd/internal/config"
)

// ── Keybinding registry ──────────────────────────────────────────────
//
// One Action per reboundable UI action. Context scopes the namespace (the
// same key means different things on different surfaces); Keys are the
// default bindings — a list, because several actions are aliased today
// ("enter / l", "j / k", "h / q / esc"); Desc feeds the help overlay and
// README (regenerated via `make docs`), replacing the divergent
// HelpSections table in keys.go.
//
// Dispatch resolves pressed keys through a resolved Keymap instead of
// matching literals, which is what makes user-side rebinding possible via
// the `[keys.<context>]` TOML block (see internal/config keys parsing).
//
// Non-goals (matching the #53 proposal): no multi-key sequences beyond the
// existing chord prefixes, no per-folder bindings, no macros.

// Context is a UI surface with its own binding namespace.
type Context string

const (
	CtxInbox   Context = "inbox"
	CtxReader  Context = "reader"
	CtxCompose Context = "compose"
	CtxPresend Context = "presend"
)

// Action is one reboundable UI action.
// Action names — the stable identifiers the dispatch switches on.
// The registry below and the [keys.<context>] TOML block both use them.
const (
	actAcceptOrNextField = "accept_or_next_field"
	actAiHandoff = "ai_handoff"
	actArchive = "archive"
	actAttach = "attach"
	actAttachPicker = "attach_picker"
	actAttachmentOpen = "attachment_open"
	actCancel = "cancel"
	actCollapseGroup = "collapse_group"
	actCommandLine = "command_line"
	actCompose = "compose"
	actContinueDraft = "continue_draft"
	actCycleFrom = "cycle_from"
	actCycleSuggestion = "cycle_suggestion"
	actDelete = "delete"
	actDeleteForever = "delete_forever"
	actDiscard = "discard"
	actDownloadEml = "download_eml"
	actEditBody = "edit_body"
	actFilter = "filter"
	actForward = "forward"
	actGoBack = "go_back"
	actGoBottom = "go_bottom"
	actGoTop = "go_top"
	actGotoArchive = "goto_archive"
	actGotoDrafts = "goto_drafts"
	actGotoEverything = "goto_everything"
	actGotoFeed = "goto_feed"
	actGotoInbox = "goto_inbox"
	actGotoPapertrail = "goto_papertrail"
	actGotoScheduled = "goto_scheduled"
	actGotoScreenedout = "goto_screenedout"
	actGotoSent = "goto_sent"
	actGotoSomeday = "goto_someday"
	actGotoSpam = "goto_spam"
	actGotoToscreen = "goto_toscreen"
	actGotoTrash = "goto_trash"
	actGotoWaiting = "goto_waiting"
	actGotoWork = "goto_work"
	actHelp = "help"
	actImapSearch = "imap_search"
	actLinkOpen = "link_open"
	actLinkOpen2digit = "link_open_2digit"
	actMark = "mark"
	actMarkAllRead = "mark_all_read"
	actMoveArchive = "move_archive"
	actMoveDown = "move_down"
	actMoveFeed = "move_feed"
	actMoveInbox = "move_inbox"
	actMovePapertrail = "move_papertrail"
	actMoveScheduled = "move_scheduled"
	actMoveScreenedout = "move_screenedout"
	actMoveSent = "move_sent"
	actMoveSomeday = "move_someday"
	actMoveToscreen = "move_toscreen"
	actMoveTrash = "move_trash"
	actMoveUp = "move_up"
	actMoveWaiting = "move_waiting"
	actMoveWork = "move_work"
	actMoveWorkMove = "move_work_move"
	actNextFolder = "next_folder"
	actNextUnread = "next_unread"
	actNotifyDomain = "notify_domain"
	actNotifySender = "notify_sender"
	actOpenBrowser = "open_browser"
	actOpenEditor = "open_editor"
	actOpenEmail = "open_email"
	actOpenW3m = "open_w3m"
	actOpenWebVersion = "open_web_version"
	actPageDown = "page_down"
	actPageUp = "page_up"
	actPrevFolder = "prev_folder"
	actPreview = "preview"
	actQuit = "quit"
	actReact = "react"
	actReload = "reload"
	actRemoveAttachment = "remove_attachment"
	actReply = "reply"
	actReplyAll = "reply_all"
	actRsvpAccept = "rsvp_accept"
	actRsvpDecline = "rsvp_decline"
	actRsvpOpen = "rsvp_open"
	actRsvpTentative = "rsvp_tentative"
	actSaveDraft = "save_draft"
	actScreenApprove = "screen_approve"
	actScreenApproveDomain = "screen_approve_domain"
	actScreenBlock = "screen_block"
	actScreenBlockDomain = "screen_block_domain"
	actScreenDryRun = "screen_dry_run"
	actScreenFeed = "screen_feed"
	actScreenPapertrail = "screen_papertrail"
	actScreenSpam = "screen_spam"
	actSend = "send"
	actSendLater = "send_later"
	actSenderView = "sender_view"
	actShowHeaders = "show_headers"
	actSortDateNewest = "sort_date_newest"
	actSortDateOldest = "sort_date_oldest"
	actSortFromAsc = "sort_from_asc"
	actSortFromDesc = "sort_from_desc"
	actSortSizeAsc = "sort_size_asc"
	actSortSizeDesc = "sort_size_desc"
	actSortSubjectAsc = "sort_subject_asc"
	actSortSubjectDesc = "sort_subject_desc"
	actSpellCheck = "spell_check"
	actSwitchAccount = "switch_account"
	actTabByNumber = "tab_by_number"
	actThread = "thread"
	actToggleCcBcc = "toggle_cc_bcc"
	actToggleRead = "toggle_read"
	actToggleUnreadOnly = "toggle_unread_only"
	actUndo = "undo"
	actUnsubscribe = "unsubscribe"
)

type Action struct {
	Context Context
	Name    string
	Keys    []string // default bindings; first = help-facing primary
	Desc    string
}

// defaultActions is the single source of truth for all keybindings: the
// resolved Keymap and the help overlay both derive from it.
var defaultActions = []Action{
	// ── inbox ────────────────────────────────────────────────────────
	{CtxInbox, "move_down", []string{"j", "down"}, "move down"},
	{CtxInbox, "move_up", []string{"k", "up"}, "move up"},
	{CtxInbox, "page_down", []string{"d", "ctrl+d"}, "page down (ctrl+d also loads more on the last row)"},
	{CtxInbox, "page_up", []string{"u", "ctrl+u"}, "page up"},
	{CtxInbox, "go_top", []string{"gg"}, "jump to top"},
	{CtxInbox, "go_bottom", []string{"G"}, "jump to bottom"},
	{CtxInbox, "open_email", []string{"enter", "l"}, "open email"},
	{CtxInbox, "go_back", []string{"esc", "h"}, "back one level — clears marks and the / filter, closes Search / Thread / Sender / Merged views (the Z unread-only toggle too) and falls through to page-up when nothing is open"},
	{CtxInbox, "next_folder", []string{"L", "]", "tab"}, "next folder tab"},
	{CtxInbox, "prev_folder", []string{"H", "[", "shift+tab"}, "previous folder tab"},
	{CtxInbox, "goto_inbox", []string{"gi"}, "go to Inbox"},
	{CtxInbox, "goto_archive", []string{"ga"}, "go to Archive"},
	{CtxInbox, "goto_feed", []string{"gf"}, "go to Feed"},
	{CtxInbox, "goto_papertrail", []string{"gp"}, "go to PaperTrail"},
	{CtxInbox, "goto_trash", []string{"gt"}, "go to Trash"},
	{CtxInbox, "goto_sent", []string{"gs"}, "go to Sent"},
	{CtxInbox, "goto_toscreen", []string{"gk"}, "go to ToScreen"},
	{CtxInbox, "goto_screenedout", []string{"go"}, "go to ScreenedOut"},
	{CtxInbox, "goto_waiting", []string{"gw"}, "go to Waiting"},
	{CtxInbox, "goto_scheduled", []string{"gc"}, "go to Scheduled"},
	{CtxInbox, "goto_work", []string{"gb"}, "go to Work (if configured)"},
	{CtxInbox, "goto_someday", []string{"gm"}, "go to Someday"},
	{CtxInbox, "goto_drafts", []string{"gd"}, "go to Drafts (its tab if in tab_order, else off-tab)"},
	{CtxInbox, "goto_everything", []string{"ge"}, "go to Everything — latest 50 emails across all folders"},
	{CtxInbox, "goto_spam", []string{"gS"}, "go to Spam (its tab if in tab_order, else off-tab)"},
	{CtxInbox, "screen_approve", []string{"I"}, "approve sender → screened_in.txt + move to Inbox (removes from blocked lists)"},
	{CtxInbox, "screen_block", []string{"O"}, "block sender → screened_out.txt + move to ScreenedOut (removes from screened_in)"},
	{CtxInbox, "screen_spam", []string{"$"}, "mark as Spam → spam.txt + move to Spam (removes from screened_in/out)"},
	{CtxInbox, "screen_feed", []string{"F"}, "mark as Feed → feed.txt + move to Feed"},
	{CtxInbox, "screen_papertrail", []string{"P"}, "mark as PaperTrail → papertrail.txt + move to PaperTrail"},
	{CtxInbox, "screen_approve_domain", []string{"Di"}, "approve whole DOMAIN → @domain.tld appended to screened_in.txt (y/n)"},
	{CtxInbox, "screen_block_domain", []string{"Do"}, "block whole DOMAIN → @domain.tld appended to screened_out.txt (y/n)"},
	{CtxInbox, "archive", []string{"A"}, "archive (move to Archive, no screener update)"},
	{CtxInbox, "move_work", []string{"B"}, "move to Work/business (no screener update, if configured)"},
	{CtxInbox, "screen_dry_run", []string{"S"}, "dry-run screen inbox (loaded emails), then y/n"},
	{CtxInbox, "collapse_group", []string{"za"}, "ToScreen: collapse/expand the recipient group under the cursor"},
	{CtxInbox, "delete", []string{"x"}, "delete → Trash"},
	{CtxInbox, "move_inbox", []string{"Mi"}, "move to Inbox"},
	{CtxInbox, "move_archive", []string{"Ma"}, "move to Archive"},
	{CtxInbox, "move_feed", []string{"Mf"}, "move to Feed"},
	{CtxInbox, "move_papertrail", []string{"Mp"}, "move to PaperTrail"},
	{CtxInbox, "move_trash", []string{"Mt"}, "move to Trash"},
	{CtxInbox, "move_sent", []string{"Ms"}, "move to Sent"},
	{CtxInbox, "move_screenedout", []string{"Mo"}, "move to ScreenedOut"},
	{CtxInbox, "move_waiting", []string{"Mw"}, "move to Waiting"},
	{CtxInbox, "move_scheduled", []string{"Mc"}, "move to Scheduled"},
	{CtxInbox, "move_work_move", []string{"Mb"}, "move to Work (if configured)"},
	{CtxInbox, "move_someday", []string{"Mm"}, "move to Someday"},
	{CtxInbox, "move_toscreen", []string{"Mk"}, "move to ToScreen"},
	{CtxInbox, "mark", []string{"m"}, "mark / unmark email (or every member of a ≡ merged row) + advance cursor"},
	{CtxInbox, "undo", []string{"U"}, "undo last move or delete (reverses x, A, M* — not screener actions)"},
	{CtxInbox, "delete_forever", []string{"X"}, "permanently delete marked or cursor email(s) — no undo (Trash only)"},
	{CtxInbox, "tab_by_number", []string{"1-9"}, "jump to folder tab by number (leader: <space>1 … <space>9)"},
	{CtxInbox, "imap_search", []string{"ctrl+/"}, "IMAP search ALL emails on server (From + Subject) (also <space>/)"},
	{CtxInbox, "toggle_read", []string{"n"}, "toggle read/unread (marked or cursor)"},
	{CtxInbox, "next_unread", []string{"N"}, "jump to next unread email"},
	{CtxInbox, "mark_all_read", []string{"ctrl+n"}, "mark all in current folder as read"},
	{CtxInbox, "reload", []string{"R"}, "reload / refresh folder"},
	{CtxInbox, "reply", []string{"r"}, "reply (in Sent: reply to the original To)"},
	{CtxInbox, "reply_all", []string{"ctrl+r"}, "reply-all — reply to sender + all CC recipients"},
	{CtxInbox, "react", []string{"ctrl+e"}, "react with emoji"},
	{CtxInbox, "forward", []string{"f"}, "forward email"},
	{CtxInbox, "thread", []string{"T"}, "show full conversation thread across folders"},
	{CtxInbox, "sender_view", []string{"ctrl+v"}, "show all emails from this sender, across all folders"},
	{CtxInbox, "command_line", []string{":"}, "open the : command line (tab completes)"},
	{CtxInbox, "compose", []string{"c"}, "compose new email"},
	{CtxInbox, "filter", []string{"/"}, "filter loaded emails (From + Subject, in-memory)"},
	{CtxInbox, "toggle_unread_only", []string{"Z"}, "toggle unread-only view (zoomed out/zero inbox)"},
	{CtxInbox, "sort_date_newest", []string{",m"}, "sort by date, newest first"},
	{CtxInbox, "sort_date_oldest", []string{",M"}, "sort by date, oldest first"},
	{CtxInbox, "sort_from_asc", []string{",a"}, "sort by from, A→Z"},
	{CtxInbox, "sort_from_desc", []string{",A"}, "sort by from, Z→A"},
	{CtxInbox, "sort_size_asc", []string{",s"}, "sort by size, smallest first"},
	{CtxInbox, "sort_size_desc", []string{",S"}, "sort by size, largest first"},
	{CtxInbox, "sort_subject_asc", []string{",n"}, "sort by subject, A→Z"},
	{CtxInbox, "sort_subject_desc", []string{",N"}, "sort by subject, Z→A"},

	{CtxInbox, "switch_account", []string{"ctrl+a"}, "switch account (if multiple configured)"},
	{CtxInbox, "help", []string{"?"}, "toggle help overlay (type to filter)"},
	{CtxInbox, "quit", []string{"q", "ctrl+c"}, "quit neomd"},

	// ── reader ───────────────────────────────────────────────────────
	// NOTE: the merged-row variant of open ("enter / l / T on ≡ merged row")
	//       is dispatch logic inside inbox.open_email, not its own action.
	{CtxReader, "go_back", []string{"esc", "h", "q"}, "back to inbox"},
	{CtxReader, "attachment_open", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}, "download attachment N to ~/Downloads and open with xdg-open"},
	{CtxReader, "link_open", []string{"space+1-0"}, "open link 1-10 in $BROWSER (0 = 10th link)"},
	{CtxReader, "link_open_2digit", []string{"space+l11-99"}, "open link 11-99 in $BROWSER (e.g. space+l26 for [26])"},
	{CtxReader, "move_down", []string{"down", "j"}, "scroll one line down"},
	{CtxReader, "move_up", []string{"up", "k"}, "scroll one line up"},
	{CtxReader, "page_down", []string{"d", "ctrl+d"}, "scroll half a page down"},
	{CtxReader, "page_up", []string{"u", "ctrl+u"}, "scroll half a page up"},
	{CtxReader, "open_editor", []string{"e"}, "open in $EDITOR read-only — search, copy, vim motions"},
	{CtxReader, "continue_draft", []string{"E"}, "continue draft — re-open as editable compose (Drafts folder)"},
	{CtxReader, "open_w3m", []string{"o"}, "open in w3m (terminal browser)"},
	{CtxReader, "open_browser", []string{"O"}, "open in $BROWSER (GUI browser, images shown)"},
	{CtxReader, "open_web_version", []string{"ctrl+o"}, "open web version / newsletter URL in $BROWSER"},
	{CtxReader, "reply", []string{"r"}, "reply (in Sent: reply to the original To)"},
	{CtxReader, "reply_all", []string{"ctrl+r"}, "reply-all — reply to sender + all CC recipients"},
	{CtxReader, "react", []string{"ctrl+e"}, "react with emoji"},
	{CtxReader, "forward", []string{"f"}, "forward email"},
	{CtxReader, "thread", []string{"T"}, "show full conversation thread across folders"},
	{CtxReader, "screen_approve_domain", []string{"Di"}, "approve whole DOMAIN → @domain.tld appended to screened_in.txt (y/n)"},
	{CtxReader, "screen_block_domain", []string{"Do"}, "block whole DOMAIN → @domain.tld appended to screened_out.txt (y/n)"},
	{CtxReader, "show_headers", []string{"space+h"}, "show key mail headers — press again for all headers, again to return"},
	{CtxReader, "unsubscribe", []string{"space+u"}, "unsubscribe — List-Unsubscribe https link opens in $BROWSER, mailto: prefills a compose"},
	{CtxReader, "download_eml", []string{"space+d"}, "download raw email source (.eml) to ~/Downloads"},
	{CtxReader, "notify_sender", []string{"space+b"}, "append open email's sender to notify.txt (desktop notifications opt-in; \"bell\")"},
	{CtxReader, "notify_domain", []string{"space+B"}, "append @domain of open email's sender to notify.txt"},
	{CtxReader, "rsvp_accept", []string{"space+va"}, "RSVP accept — send iMIP REPLY to organizer"},
	{CtxReader, "rsvp_decline", []string{"space+vd"}, "RSVP decline"},
	{CtxReader, "rsvp_tentative", []string{"space+vt"}, "RSVP tentative"},
	{CtxReader, "rsvp_open", []string{"space+vo"}, "open .ics in [calendar].open_command"},

	// ── compose ──────────────────────────────────────────────────────
	{CtxCompose, "accept_or_next_field", []string{"tab"}, "accept autocomplete suggestion or next field"},
	{CtxCompose, "cycle_suggestion", []string{"ctrl+n", "ctrl+p"}, "cycle through address suggestions"},
	{CtxCompose, "open_editor", []string{"enter"}, "open $EDITOR with a .md temp file (on Subject)"},
	{CtxCompose, "attach_picker", []string{"ctrl+t"}, "attach file inline (yazi picker)"},
	{CtxCompose, "cancel", []string{"esc"}, "cancel"},

	// ── pre-send ─────────────────────────────────────────────────────
	{CtxPresend, "toggle_cc_bcc", []string{"ctrl+b"}, "toggle Cc+Bcc fields (both hidden by default)"},
	{CtxPresend, "cycle_from", []string{"ctrl+f"}, "cycle From address through all accounts + [[senders]] aliases"},
	{CtxPresend, "attach", []string{"a"}, "attach file via yazi file picker (or $NEOMD_FILE_PICKER)"},
	{CtxPresend, "remove_attachment", []string{"D"}, "remove last attachment"},
	{CtxPresend, "save_draft", []string{"d"}, "save to Drafts folder (IMAP APPEND with \\Draft flag)"},
	{CtxPresend, "send_later", []string{"l"}, "send later — queue in Scheduled folder (+2h, 17:30, tomorrow 09:00, …); the headless daemon delivers it"},
	{CtxPresend, "spell_check", []string{"s"}, "spell check — open in nvim with spell on, jump to first error"},
	{CtxPresend, "discard", []string{"esc", "x"}, "back to compose — the pre-send state is kept, only the review is left"},
	{CtxPresend, "preview", []string{"p"}, "preview email in $BROWSER (images rendered, same as recipient sees)"},
	{CtxPresend, "edit_body", []string{"e"}, "re-open editor to edit body"},
	{CtxPresend, "ai_handoff", []string{"i"}, "AI handoff — write draft to temp file, spawn [ai].command (default `claude`; quit the tool to return to neomd, edits round-trip back)"},
	{CtxPresend, "send", []string{"enter"}, "confirm and send"},
}

// keyToLabel mirrors the [folders] keyToLabel idea: chord prefixes are
// configurable separately (point 4 of the #53 proposal) and their status-bar
// menus render from the resolved table.
type chordPrefix struct {
	Key     string
	Label   string // e.g. "go to"
	Menu    string // resolved-menu hint string rendered in the status bar
}

// defaultChords are the chord PREFIX keys (the second key of each chord is
// resolved through the matching context's action table).
var defaultChords = []chordPrefix{
	{Key: "g", Label: "go to", Menu: "go to:  gi inbox  ga archive  gf feed  gp papertrail  gt trash  gs sent  gk toscreen  go screened-out  gw waiting  gc scheduled  gm someday  gd drafts  gS spam  ge everything  gg top"},
	{Key: " ", Label: "leader", Menu: "leader:  1-9 folder tab  / IMAP search  c contacts  S scan spy pixels  t tags  n note  w welcome  (esc to cancel)"},
	{Key: "M", Label: "move to", Menu: "move to:  Mi inbox  Ma archive  Mf feed  Mp papertrail  Mt trash  Mo screened-out  Mw waiting  Mc scheduled  Mm someday"},
	{Key: "D", Label: "domain screen", Menu: "domain screen:  Di in (@domain → screened_in)  Do out (@domain → screened_out)  (esc to cancel)"},
	{Key: "z", Label: "fold", Menu: "fold:  za toggle group  (esc to cancel)"},
	{Key: ",", Label: "sort", Menu: "sort:  ,m date↓  ,M date↑  ,a from A-Z  ,A from Z-A  ,s size↑  ,S size↓  ,n subject A-Z  ,N subject Z-A"},
}

// Keymap resolves pressed keys to actions per context.
// byKey: context → key → action name; byAction: context → action → keys
// (the resolved table, for help rendering).
type Keymap struct {
	byKey    map[Context]map[string]string
	byAction map[Context]map[string][]string
}

// keyOverrides converts the config's string-keyed [keys.<context>] tables
// into Context-keyed override maps for ResolveKeymap.
func keyOverrides(cfg *config.Config) map[Context]map[string][]string {
	if cfg == nil || cfg.Keys.Contexts == nil {
		return nil
	}
	out := make(map[Context]map[string][]string, len(cfg.Keys.Contexts))
	for ctx, actions := range cfg.Keys.Contexts {
		out[Context(ctx)] = actions
	}
	return out
}

// DefaultKeymap returns the built-in bindings, byte-for-byte the behavior
// before the [keys] block existed.
func DefaultKeymap() *Keymap {
	km := newKeymap()
	for _, a := range defaultActions {
		for _, key := range a.Keys {
			if err := km.claim(a.Context, key, a.Name); err != nil {
				// Defaults must be conflict-free; a duplicate here is a bug.
				panic(fmt.Sprintf("default keymap: %v", err))
			}
		}
	}
	return km
}

// ResolveKeymap merges user overrides onto the defaults. An override
// replaces an action's key list entirely (it does not append). Claiming is
// two-phase: every overridden action's current keys are freed FIRST, then
// the new keys are claimed — so a rotation ("j takes h's role, k takes
// j's, …") works without tripping the conflict detector on intermediate
// states. Validation afterwards: unknown context or action name, and any
// key claimed by two actions in the same context, fail with an error
// naming the conflict.
func ResolveKeymap(overrides map[Context]map[string][]string) (*Keymap, error) {
	km := DefaultKeymap()
	// Deterministic order so error messages are stable.
	ctxs := make([]Context, 0, len(overrides))
	for ctx := range overrides {
		ctxs = append(ctxs, ctx)
	}
	sort.Slice(ctxs, func(i, j int) bool { return ctxs[i] < ctxs[j] })

	// Phase 1 — validate and free. Unknown actions and malformed lists are
	// reported before anything is claimed.
	type pending struct {
		ctx  Context
		name string
		keys []string
	}
	pend := make([]pending, 0, len(overrides))
	for _, ctx := range ctxs {
		actions := overrides[ctx]
		names := make([]string, 0, len(actions))
		for name := range actions {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			keys := actions[name]
			if len(km.byAction[ctx][name]) == 0 {
				return nil, fmt.Errorf("keys.%s: unknown action %q", ctx, name)
			}
			if len(keys) == 0 {
				return nil, fmt.Errorf("keys.%s: action %q has no keys", ctx, name)
			}
			// Deduplicate the override itself: a repeated alias is a no-op.
			deduped := make([]string, 0, len(keys))
			seen := map[string]bool{}
			for _, key := range keys {
				if !seen[key] {
					seen[key] = true
					deduped = append(deduped, key)
				}
			}
			keys = deduped
			// Free the action's current keys and list (phase 1 of the
			// two-phase claim); claim() appends to the action's list, so the
			// old list must go now, not in phase 2.
			for _, old := range km.byAction[ctx][name] {
				delete(km.byKey[ctx], old)
			}
			km.byAction[ctx][name] = nil
			pend = append(pend, pending{ctx: ctx, name: name, keys: keys})
		}
	}

	// Phase 2 — claim all new keys, with conflict detection.
	for _, p := range pend {
		for _, key := range p.keys {
			if err := km.claim(p.ctx, key, p.name); err != nil {
				return nil, fmt.Errorf("keys.%s: %w", p.ctx, err)
			}
		}
	}
	return km, nil
}

func newKeymap() *Keymap {
	return &Keymap{
		byKey:    make(map[Context]map[string]string),
		byAction: make(map[Context]map[string][]string),
	}
}

// claim binds key → action within one context, rejecting cross-action
// conflicts. Same-action repeats are a no-op (an alias listed twice).
func (k *Keymap) claim(ctx Context, key, name string) error {
	if k.byKey[ctx] == nil {
		k.byKey[ctx] = make(map[string]string)
	}
	if k.byAction[ctx] == nil {
		k.byAction[ctx] = make(map[string][]string)
	}
	if owner, taken := k.byKey[ctx][key]; taken && owner != name {
		return fmt.Errorf("key %q is claimed by both %q and %q", key, owner, name)
	}
	k.byKey[ctx][key] = name
	k.byAction[ctx][name] = appendUnique(k.byAction[ctx][name], key)
	return nil
}

func appendUnique(list []string, s string) []string {
	for _, v := range list {
		if v == s {
			return list
		}
	}
	return append(list, s)
}

// Match resolves a pressed key within one context.
func (k *Keymap) Match(ctx Context, key string) (string, bool) {
	action, ok := k.byKey[ctx][key]
	return action, ok
}

// keymapOr returns the model's resolved keymap, falling back to the
// built-in defaults for hand-built models (tests construct Model literals
// without New(); before the [keys] feature the bindings were hardcoded,
// so nil means the defaults, not "nothing bound").
func (m Model) keymapOr() *Keymap {
	if m.keys != nil {
		return m.keys
	}
	return DefaultKeymap()
}

// KeysFor returns the resolved bindings of one action (help overlay).
func (k *Keymap) KeysFor(ctx Context, action string) []string {
	return k.byAction[ctx][action]
}

// Chords returns the chord prefixes in resolution order.
func (k *Keymap) Chords() []chordPrefix { return defaultChords }

// ChordMenu returns the status-bar hint for a chord prefix key.
func (k *Keymap) ChordMenu(key string) string {
	for _, c := range defaultChords {
		if c.Key == key {
			return c.Menu
		}
	}
	return ""
}

// contextNames returns the known contexts, for validation error messages.
func contextNames() string {
	names := []string{string(CtxInbox), string(CtxReader), string(CtxCompose), string(CtxPresend)}
	return strings.Join(names, ", ")
}
