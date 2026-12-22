---
title: Keybindings
weight: 2
---

Press `?` inside neomd to open the interactive help overlay. Start typing to filter shortcuts.

{{< callout type="info" >}}
The tables below are generated from [`internal/ui/keys.go`](https://github.com/ssp-data/neomd/blob/main/internal/ui/keys.go).
To update both the help overlay and this document at once, edit that file and run `make docs`.
{{< /callout >}}

<!-- keybindings-start -->

### Navigation

| Key | Action |
|-----|--------|
| `j / k` | move down / up |
| `d / u` | page down / up in inbox/help (ctrl+d / ctrl+u also page, vim-style) |
| `j / d  (last row)` | load the next inbox_count older emails of the folder (status: Loading more…) |
| `gg` | jump to top |
| `G` | jump to bottom |
| `enter / l` | open email |
| `h / q / esc` | back to inbox (from reader) |
| `h / esc  (inbox)` | back one level — clear marks, close a temporary view (Search / Thread / Sender / Merged) or clear the / filter and Z unread-only |
| `?` | toggle help overlay (type to filter) |


### Folders

| Key | Action |
|-----|--------|
| `L / ] / tab` | next folder tab |
| `H / [ / shift+tab` | previous folder tab |
| `gi` | go to Inbox |
| `ga` | go to Archive |
| `gf` | go to Feed |
| `gp` | go to PaperTrail |
| `gt` | go to Trash |
| `gs` | go to Sent |
| `gk` | go to ToScreen |
| `go` | go to ScreenedOut |
| `gw` | go to Waiting |
| `gc` | go to Scheduled (calendar) |
| `gb` | go to Work (if configured) |
| `gm` | go to Someday |
| `gd` | go to Drafts (its tab if in tab_order, else off-tab) |
| `ge` | go to Everything — latest 50 emails across all folders |
| `gS` | go to Spam (its tab if in tab_order, else off-tab) |


### Screener  (marked or cursor, any folder)

| Key | Action |
|-----|--------|
| `I` | approve sender → screened_in.txt + move to Inbox (removes from blocked lists) |
| `O` | block sender → screened_out.txt + move to ScreenedOut (removes from screened_in) |
| `$` | mark as Spam → spam.txt + move to Spam (removes from screened_in/out) |
| `F` | mark as Feed → feed.txt + move to Feed |
| `P` | mark as PaperTrail → papertrail.txt + move to PaperTrail |
| `Di` | approve whole DOMAIN → @domain.tld appended to screened_in.txt (cursor or open email; y/n) |
| `Do` | block whole DOMAIN → @domain.tld appended to screened_out.txt (cursor or open email; y/n) |
| `A` | archive (move to Archive, no screener update) |
| `B` | move to Work/business (no screener update, if configured) |
| `S` | dry-run screen inbox (loaded emails), then y/n |
| `za` | ToScreen: collapse/expand the recipient group under the cursor (grouped by To address) |
| `enter / l  (on group header)` | ToScreen: collapse/expand that recipient group |


### Move  (marked or cursor, no screener update)

| Key | Action |
|-----|--------|
| `x` | delete → Trash |
| `Mi` | move to Inbox |
| `Ma` | move to Archive |
| `Mf` | move to Feed |
| `Mp` | move to PaperTrail |
| `Mt` | move to Trash |
| `Ms` | move to Sent |
| `Mo` | move to ScreenedOut |
| `Mw` | move to Waiting |
| `Mc` | move to Scheduled |
| `Mb` | move to Work (if configured) |
| `Mm` | move to Someday |
| `Mk` | move to ToScreen |


### Multi-select & Undo

| Key | Action |
|-----|--------|
| `m` | mark / unmark email (or every member of a ≡ merged row) + advance cursor |
| `esc` | clear all marks |
| `U` | undo last move or delete (reverses x, A, M* — not screener actions) |
| `X  (Trash only)` | permanently delete marked or cursor email(s) — no undo |


### Leader Key Mappings (space prefix)

| Key | Action |
|-----|--------|
| `<space>1 … <space>9` | jump to folder tab by number (Inbox=1, ToScreen=2, …) |
| `<space>/` | IMAP search ALL emails on server (From + Subject); esc / ctrl+c cancels a running search, 30s timeout |
| `<space>c` | contacts picker — browse harvested + [contacts] file names; / filter, y copy address, Y copy "Name <addr>", enter compose to contact |
| `<space>S` | scan current folder for spy pixels (skips already scanned) |
| `<space>t` | tag picker — enter toggles an IMAP keyword tag on marked/cursor email(s) ([tags] enabled = false turns it off); a new tag, / find, chips show before the subject; f filters the list to emails with that tag (any of several), F clears — the filter stays on across folders until esc; D deletes a tag (asks y/n, then removes it from every email in all folders of the account); <space>t again or esc closes |
| `<space>n` | private note on the cursor/open email — popup shows the full note; e edits it in $EDITOR (empty = delete), d deletes, <space>n again or esc closes. First line shows muted after the subject (✎), the full text in the reader header. Stored as a sidecar message in [notes] folder (default neomd/Notes) keyed by Message-ID — the email itself is never touched; synced across machines; local copy in <config dir>/notes/ |
| `<space>h  (reader)` | show key mail headers (From, Reply-To, List-Id, List-Unsubscribe, Return-Path, spam verdicts, …) — press again for all headers, again to return to the email |
| `<space>u  (reader)` | unsubscribe — List-Unsubscribe https link opens in $BROWSER, mailto: prefills a compose, else first body link mentioning "unsubscribe" |
| `<space>d  (reader)` | download raw email source (.eml) to ~/Downloads |
| `<space>b  (reader)` | append open email's sender to notify.txt (desktop notifications opt-in; "bell") |
| `<space>B  (reader)` | append @domain of open email's sender to notify.txt |
| `<space>va  (reader, calendar invite)` | RSVP accept — send iMIP REPLY to organizer |
| `<space>vd  (reader, calendar invite)` | RSVP decline |
| `<space>vt  (reader, calendar invite)` | RSVP tentative |
| `<space>vo  (reader, calendar invite)` | open .ics in [calendar].open_command (default xdg-open, e.g. morgen) |
| `<space>w` | show welcome screen |


### Sort  (, prefix)

| Key | Action |
|-----|--------|
| `,m` | date newest first (default) |
| `,M` | date oldest first |
| `,a` | from A→Z |
| `,A` | from Z→A |
| `,s` | size smallest first |
| `,S` | size largest first |
| `,n` | subject A→Z |
| `,N` | subject Z→A |


### Email actions

| Key | Action |
|-----|--------|
| `n` | toggle read/unread  (marked or cursor) |
| `N` | jump to next unread email |
| `ctrl+n` | mark all in current folder as read |
| `R` | reload / refresh folder |
| `r` | reply  (from inbox or reader; in Sent: reply to the original To) |
| `ctrl+r` | reply-all — reply to sender + all CC recipients  (from inbox or reader; in Sent: original To + Cc) |
| `ctrl+e` | react with emoji  (from inbox or reader) |
| `f` | forward email  (from reader or inbox) |
| `T` | show full conversation thread across folders  (from inbox or reader) |
| `enter / l / T  (on ≡ merged row)` | open a merged group — every member across folders, newest first |
| `ctrl+v` | show all emails from this sender, across all folders  (from inbox) |
| `c` | compose new email |
| `ctrl+b  (compose/pre-send)` | toggle Cc+Bcc fields (both hidden by default) |
| `ctrl+f  (compose/pre-send)` | cycle From address through all accounts + [[senders]] aliases |
| `a  (pre-send)` | attach file via yazi file picker (or $NEOMD_FILE_PICKER) |
| `D  (pre-send)` | remove last attachment |
| `d  (pre-send)` | save to Drafts folder (IMAP APPEND with \Draft flag) |
| `l  (pre-send)` | send later — queue in Scheduled folder (+2h, 17:30, tomorrow 09:00, …); the headless daemon delivers it |
| `s  (pre-send)` | spell check — open in nvim with spell on, jump to first error |
| `p  (pre-send)` | preview email in $BROWSER (images rendered, same as recipient sees) |
| `e  (pre-send)` | re-open editor to edit body |
| `i  (pre-send)` | AI handoff — write draft to temp file, spawn [ai].command (default `claude`; quit the tool to return to neomd, edits round-trip back) |
| `enter  (pre-send)` | confirm and send (configurable via [ui].send_key, e.g. "alt+enter") |
| `1-9  (reader)` | download attachment N to ~/Downloads and open with xdg-open |
| `space+1-0  (reader)` | open link 1-10 in $BROWSER (0 = 10th link) |
| `space+l11-99  (reader)` | open link 11-99 in $BROWSER (e.g. space+l26 for [26]) |
| `e  (reader)` | open in $EDITOR read-only — search, copy, vim motions |
| `E  (reader)` | continue draft — re-open as editable compose (Drafts folder) |
| `o  (reader)` | open in w3m (terminal browser) |
| `O  (reader)` | open in $BROWSER (GUI browser, images shown) |
| `ctrl+o  (reader)` | open web version / newsletter URL in $BROWSER |
| `ctrl+a  (inbox)` | switch account  (if multiple configured) |


### Command line  (: to open, tab to complete)

| Key | Action |
|-----|--------|
| `:screen  / :s` | dry-run screen loaded inbox emails |
| `:screen-all  / :sa` | dry-run screen ALL inbox emails (no limit) |
| `:reset-toscreen  / :rts` | move all ToScreen emails back to Inbox |
| `:mark-read  / :mr` | mark all emails in current folder as read |
| `:reload  / :r` | reload current folder |
| `:check  / :ch` | show screener classification for selected email |
| `:tag-test  / :tt` | probe the server's IMAP keyword (tag) support on the selected email — save/retrieve/cleanup round trip; ":tag-test keep" leaves the keyword on the message |
| `:thread  / :t` | show full conversation for the selected email (across folders) |
| `:scan-spy-pixels  / :ssp` | scan current folder for tracking pixels (background, skips already scanned) |
| `:recover  / :rec` | reopen the most recent compose backup from ~/.cache/neomd/drafts/ |
| `:everything  / :ev` | show latest 50 emails across all folders |
| `:merge <title>  / :mg` | merge marked/cursor emails into a titled group (HEY-style); collapses to one ≡ row |
| `:merge-sender <title>  / :mgs` | like :merge, plus future mail from the cursor email's sender joins automatically |
| `:unmerge  / :umg` | on a ≡ row: dissolve the merge (y/n) · inside an opened merge: remove the cursor email |
| `:search  / :se` | IMAP search all emails on server (From + Subject + To) |
| `:delete-all  / :da` | permanently delete ALL emails in current folder (y/n) |
| `:empty-trash  / :et` | permanently delete ALL emails in Trash (y/n) |
| `:create-folders  / :cf` | create missing IMAP folders from config (safe, idempotent) |
| `:go-spam  / :spam` | open Spam folder (its tab if in tab_order, else off-tab) |
| `:debug  / :dbg` | diagnostic report — IMAP ping, config, folders, state (saved to /tmp/neomd/debug.log) |
| `:notify-test  / :nt` | fire a single test desktop notification using the current [notifications] config |
| `:quit  / :q` | quit neomd |


### Composing

| Key | Action |
|-----|--------|
| `tab  (To/Cc/Bcc)` | accept autocomplete suggestion or next field |
| `ctrl+n / ctrl+p / arrows  (To/Cc/Bcc)` | cycle through address suggestions |
| `enter  (on Subject)` | open $EDITOR with a .md temp file |
| `esc` | cancel |


### General

| Key | Action |
|-----|--------|
| `/` | filter loaded emails (From + Subject, in-memory) |
| `Z` | toggle unread-only view (zoomed out/zero inbox) |
| `<space>/  or  :search` | IMAP search ALL emails on server (From + Subject) |
| `?` | toggle this help |
| `q` | quit  (from inbox) |

<!-- keybindings-end -->
