## What has changed?

neomd 0.11.0 groups the ToScreen folder by the address a mail was sent to. If you forward many addresses into one inbox, you now see at a glance whether a new sender wrote to your inquiries address, your main address or an old one, with the most important group on top. One key changed: the unread-only toggle moved from `z` to `Z`.

**Highlights**

- **ToScreen grouped by recipient** — each address gets its own section, `▾ inquiries@example.com (3)`. A mail joins the group of the first of your own addresses in `To`/`Cc` (account `from`, `alternative_emails`, `[[senders]]`); addresses only set up as a forward at your provider get their own group, and mail without a recipient lands in `other`.
- **Order follows your config** — groups appear in the order your accounts and addresses are configured, then all other addresses alphabetically, `other` last. Put the groups that matter most on top with `[screener.groups] order = ["inquiries@example.com", "*@example.org"]`.
- **Collapse with `za` or `enter`** — like folds in vim, `za` on a group header or any mail in it folds or unfolds that group; `enter` on a header does the same. Groups always start expanded and stay as you left them until you restart neomd.
- **Breaking: unread-only is now `Z`** — `z` became the fold prefix for `za`. `esc`/`h` still clears the unread-only view.

**Fixes**

- A second neomd window (or a list edited elsewhere and synced, e.g. by Syncthing) could move an approved sender back to ToScreen, because the TUI only read the screener lists at startup. The lists are now reloaded whenever the files change, before every screener action and auto-screen.
- When a screener action failed halfway, the rollback rewrote all list files and could drop entries added by another instance, along with comments and line order. It now reverts only the senders of the failed action.
- A list entry with an inline comment (`addr@example.com  # note`) could not be removed from the file, and appending to a hand-edited list without a final newline glued the new address onto the last line. Both work now.

See the Screener docs page, section "ToScreen is grouped by recipient address", for details and the config example.
