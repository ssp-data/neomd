package imap

// Providers name their system mailboxes differently — Mail.ru answers
// Корзина/Отправленные/Черновики/Спам, a Russian-language Gmail nests
// [Gmail]/Корзина, a personal Yandex mailbox calls the trash "Удаленные" and a
// Yandex 360 domain mailbox calls it Trash — but all of them declare the *role*
// in the LIST attributes (SPECIAL-USE, or XLIST on Mail.ru). Verified live
// 2026-12-14 on five connections: 2×Mail.ru, 2×Yandex, Gmail each returned
// \Trash / \Sent / \Drafts and either \Junk or \Spam.
//
// So instead of requiring one [folders] block per provider (impossible today:
// it is a single global table shared by every account), neomd keeps the
// configured name and redirects it to the mailbox that actually carries the
// role. A configured name that exists on the server is never touched, which
// keeps behaviour on a matching server byte-for-byte unchanged.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// FolderRole is a configured folder whose server-side name varies by provider.
type FolderRole string

const (
	RoleTrash  FolderRole = "trash"
	RoleSent   FolderRole = "sent"
	RoleDrafts FolderRole = "drafts"
	RoleSpam   FolderRole = "spam"
)

// roleAttrs lists the LIST attributes that declare each role. Both spellings of
// the spam role are required: Mail.ru answers \Spam (its XLIST vocabulary) while
// Gmail and Yandex answer \Junk (SPECIAL-USE), and matching only one leaves the
// other provider blind. \Archive is deliberately absent — on Gmail the mailbox
// with \All/\Archive is "All Mail", which contains every message, and mapping
// the archive role to it would empty the folder on the first `ga`.
var roleAttrs = map[FolderRole][]string{
	RoleTrash:  {`\Trash`},
	RoleSent:   {`\Sent`},
	RoleDrafts: {`\Drafts`},
	RoleSpam:   {`\Junk`, `\Spam`},
}

// FolderNames carries the configured mailbox names for the roles neomd depends
// on. It is supplied per account because it comes from [folders] and may be
// overridden per account later; empty entries are ignored.
type FolderNames struct {
	Trash  string
	Sent   string
	Drafts string
	Spam   string
}

// wanted returns the configured-name → role table, dropping empty names and
// names configured twice (an ambiguous mapping is not worth guessing at).
func (f FolderNames) wanted() map[string]FolderRole {
	out := map[string]FolderRole{}
	for _, e := range []struct {
		name string
		role FolderRole
	}{{f.Trash, RoleTrash}, {f.Sent, RoleSent}, {f.Drafts, RoleDrafts}, {f.Spam, RoleSpam}} {
		if e.name == "" {
			continue
		}
		if prev, dup := out[e.name]; dup {
			// e.g. trash and sent both set to "X": leave both alone.
			delete(out, e.name)
			_ = prev
			continue
		}
		out[e.name] = e.role
	}
	return out
}

// resolveFolderNames is the pure half of the mapping, so it can be tested
// against the exact LIST shapes recorded from each provider.
//
// It returns aliases (configured name → mailbox to use instead) for every
// configured name that is absent from the server but has exactly one
// role-declaring mailbox, and skipped (configured name → why it was left alone)
// for the rest. Existing names never appear in either map.
func resolveFolderNames(listed []*imap.ListData, wanted map[string]FolderRole) (aliases, skipped map[string]string) {
	aliases, skipped = map[string]string{}, map[string]string{}
	if len(wanted) == 0 {
		return aliases, skipped
	}

	exists := map[string]bool{}
	byRole := map[FolderRole][]string{}
	for _, m := range listed {
		if m == nil || m.Mailbox == "" {
			continue
		}
		exists[m.Mailbox] = true
		// INBOX is the one mailbox whose name is case-insensitive (RFC 9051
		// §5.1); other spellings are exact.
		if strings.EqualFold(m.Mailbox, "INBOX") {
			exists["INBOX"] = true
		}
		if hasAttr(m.Attrs, `\Noselect`) {
			continue // a container, not a folder mail can live in
		}
		for role, attrs := range roleAttrs {
			if a := firstAttr(m.Attrs, attrs); a != "" {
				byRole[role] = append(byRole[role], m.Mailbox)
			}
		}
	}

	for name, role := range wanted {
		if exists[name] {
			continue // the config already matches this server
		}
		cands := append([]string(nil), byRole[role]...)
		if len(cands) == 0 {
			skipped[name] = fmt.Sprintf("no mailbox declares %s", strings.Join(roleAttrs[role], " or "))
			continue
		}
		// Prefer the shallowest, then the shortest, then alphabetical: the
		// system mailbox itself rather than a subfolder of it, and a stable
		// choice when a server declares the role more than once.
		sort.Slice(cands, func(i, j int) bool {
			di, dj := strings.Count(cands[i], "/")+strings.Count(cands[i], "|"), strings.Count(cands[j], "/")+strings.Count(cands[j], "|")
			if di != dj {
				return di < dj
			}
			if len(cands[i]) != len(cands[j]) {
				return len(cands[i]) < len(cands[j])
			}
			return cands[i] < cands[j]
		})
		if len(cands) > 1 {
			skipped[name] = fmt.Sprintf("%s declared by %d mailboxes (%s), not guessing",
				strings.Join(roleAttrs[role], "/"), len(cands), strings.Join(cands, ", "))
			// Ambiguity is still far better than a guaranteed-nonexistent name:
			// alias to the preferred candidate rather than leaving the error.
			aliases[name] = cands[0]
			continue
		}
		aliases[name] = cands[0]
	}
	return aliases, skipped
}

func hasAttr(attrs []imap.MailboxAttr, want string) bool {
	for _, a := range attrs {
		if strings.EqualFold(string(a), want) {
			return true
		}
	}
	return false
}

func firstAttr(attrs []imap.MailboxAttr, wants []string) string {
	for _, w := range wants {
		if hasAttr(attrs, w) {
			return w
		}
	}
	return ""
}

// bindFolders reads the server's LIST once, after login, and stores the
// configured-name → actual-mailbox redirections. Called from connect() with
// c.mu held, so the maps below need no lock of their own: every folder-taking
// operation runs under the same mutex.
//
// A LIST failure is not fatal: the client keeps using the configured names,
// which is exactly today's behaviour.
func (c *Client) bindFolders(conn *imapclient.Client) {
	c.folderMu.Lock()
	c.folderAliases, c.folderNotes = nil, nil
	if len(c.cfg.Folders.wanted()) == 0 {
		c.folderMu.Unlock()
		return
	}
	listed, err := conn.List("", "*", nil).Collect()
	if err != nil {
		c.folderMu.Unlock()
		c.logger.Debug("folder role probe failed, using configured names", "err", err)
		return
	}
	aliases, skipped := resolveFolderNames(listed, c.cfg.Folders.wanted())
	c.folderAliases, c.folderNotes = aliases, skipped
	c.folderMu.Unlock()

	if len(aliases) == 0 && len(skipped) == 0 {
		return
	}
	// Deliberately not logged at Info: bubbletea does not isolate stderr from its
	// alternate screen, so a line per resolved role lands on top of the folder
	// list (seen on a 5-account config). The mapping is readable in-app via
	// `:folders` and, when NEOMD_IMAP_TRACE is on, in the trace log.
	for from, to := range aliases {
		c.logger.Debug("folder name resolved by server role", "configured", from, "using", to, "host", c.cfg.Host)
	}
	for name, why := range skipped {
		c.logger.Debug("folder name not found and not resolved", "configured", name, "why", why, "host", c.cfg.Host)
	}
	trace(time.Now(), "bindFolders %s resolved=%d unresolved=%d", c.cfg.Host, len(aliases), len(skipped))
}

// mailboxFor maps a configured folder name onto the mailbox that carries it on
// this server. It is idempotent: a resolved mailbox is not itself an alias key,
// so applying it twice returns the same value.
func (c *Client) mailboxFor(name string) string {
	c.folderMu.RLock()
	defer c.folderMu.RUnlock()
	if actual, ok := c.folderAliases[name]; ok {
		return actual
	}
	return name
}

// FolderAliases reports the redirections in effect, and the roles that could
// not be resolved (configured name → reason). Callers use it to tell the user
// that a folder is being read under a different name.
//
// folderMu guards these maps independently of c.mu so that the UI can read them
// while no operation holds the connection lock.
func (c *Client) FolderAliases() (aliases, unresolved map[string]string) {
	c.folderMu.RLock()
	defer c.folderMu.RUnlock()
	return copyMap(c.folderAliases), copyMap(c.folderNotes)
}

func copyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
