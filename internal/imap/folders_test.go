package imap

// The provider shapes below are transcribed from live LIST responses taken
// 2026-12-14 on the user's own accounts (2×Mail.ru, personal Yandex, Yandex 360
// domain mailbox, Russian-language Gmail). imapmemserver cannot declare
// special-use attributes at all (its specialUse field has no setter), so the
// mapping is tested here as a pure function over the recorded LIST, and the
// wiring against real servers is verified by cmd/probe -folders.

import (
	"fmt"
	"testing"

	"github.com/emersion/go-imap/v2"
)

func listed(name string, delim rune, attrs ...string) *imap.ListData {
	m := &imap.ListData{Mailbox: name, Delim: delim}
	for _, a := range attrs {
		m.Attrs = append(m.Attrs, imap.MailboxAttr(a))
	}
	return m
}

// cyrillic is what [folders] holds today: Mail.ru's spellings.
var cyrillic = FolderNames{Trash: "Корзина", Sent: "Отправленные", Drafts: "Черновики", Spam: "Спам"}

func TestResolveFolderNames(t *testing.T) {
	mailru := []*imap.ListData{
		listed("INBOX", '/'),
		listed("Корзина", '/', `\Trash`),
		listed("Спам", '/', `\Spam`), // Mail.ru spells the spam role \Spam (XLIST)
		listed("Отправленные", '/', `\Sent`),
		listed("Черновики", '/', `\Drafts`),
		listed("ToScreen", '/'),
		listed("Feed", '/'),
	}
	yandexPersonal := []*imap.ListData{
		listed("INBOX", '|'),
		listed("Удаленные", '|', `\Marked`, `\Trash`),
		listed("Отправленные", '|', `\Unmarked`, `\Sent`),
		listed("Спам", '|', `\Unmarked`, `\Junk`), // \Junk, not \Spam
		listed("Черновики", '|', `\HasChildren`, `\Unmarked`, `\Drafts`),
		listed("Черновики|template", '|', `\Unmarked`, `\Templates`),
		listed("Исходящие", '|', `\Unmarked`),
	}
	yandexDomain := []*imap.ListData{
		listed("INBOX", '|'),
		listed("Trash", '|', `\Marked`, `\Trash`),
		listed("Sent", '|', `\Marked`, `\Sent`),
		listed("Spam", '|', `\Unmarked`, `\Junk`),
		listed("Drafts", '|', `\Marked`, `\Drafts`),
		listed("Drafts|template", '|', `\Unmarked`, `\Templates`),
		listed("Outbox", '|', `\Unmarked`),
	}
	gmail := []*imap.ListData{
		listed("INBOX", '/'),
		listed("[Gmail]", '/', `\HasChildren`, `\Noselect`),
		listed("[Gmail]/Корзина", '/', `\HasNoChildren`, `\Trash`),
		listed("[Gmail]/Отправленные", '/', `\HasNoChildren`, `\Sent`),
		listed("[Gmail]/Черновики", '/', `\Drafts`, `\HasNoChildren`),
		listed("[Gmail]/Спам", '/', `\HasNoChildren`, `\Junk`),
		listed("[Gmail]/Вся почта", '/', `\All`, `\HasNoChildren`),
		listed("ToScreen", '/'),
	}

	t.Run("config already matches: nothing is rewritten", func(t *testing.T) {
		a, s := resolveFolderNames(mailru, cyrillic.wanted())
		if len(a) != 0 || len(s) != 0 {
			t.Fatalf("mail.ru with Cyrillic config: aliases=%v skipped=%v, want both empty", a, s)
		}
	})

	t.Run("yandex personal: only the trash differs", func(t *testing.T) {
		a, s := resolveFolderNames(yandexPersonal, cyrillic.wanted())
		if got := fmt.Sprint(a); got != "map[Корзина:Удаленные]" {
			t.Errorf("aliases = %s, want map[Корзина:Удаленные]", got)
		}
		if len(s) != 0 {
			t.Errorf("skipped = %v, want none", s)
		}
	})

	t.Run("yandex domain: all four roles remap to English mailboxes", func(t *testing.T) {
		a, _ := resolveFolderNames(yandexDomain, cyrillic.wanted())
		want := map[string]string{"Корзина": "Trash", "Отправленные": "Sent", "Спам": "Spam", "Черновики": "Drafts"}
		if fmt.Sprint(a) != fmt.Sprint(want) {
			t.Errorf("aliases = %v, want %v", a, want)
		}
	})

	t.Run("gmail: remap into the [Gmail] container, never onto All Mail", func(t *testing.T) {
		a, _ := resolveFolderNames(gmail, cyrillic.wanted())
		want := map[string]string{
			"Корзина": "[Gmail]/Корзина", "Отправленные": "[Gmail]/Отправленные",
			"Спам": "[Gmail]/Спам", "Черновики": "[Gmail]/Черновики",
		}
		if fmt.Sprint(a) != fmt.Sprint(want) {
			t.Errorf("aliases = %v, want %v", a, want)
		}
		for configured, actual := range a {
			if actual == "[Gmail]/Вся почта" {
				t.Errorf("%s resolved to All Mail — the archive role must stay unmapped", configured)
			}
		}
	})

	t.Run("workflow folders are never roles", func(t *testing.T) {
		// ToScreen/Feed exist on mail.ru; the domain mailbox lacks them. Either way
		// they carry no role attribute, so they must not be aliased to anything.
		a, _ := resolveFolderNames(yandexDomain, FolderNames{
			Trash: "Корзина", Sent: "Отправленные", Drafts: "Черновики", Spam: "Спам",
		}.wanted())
		for configured := range a {
			if configured == "ToScreen" || configured == "Feed" {
				t.Errorf("workflow folder %q was aliased", configured)
			}
		}
	})
}

func TestResolveFolderNamesEdgeCases(t *testing.T) {
	t.Run("no attribute for a role: reported, not guessed", func(t *testing.T) {
		a, s := resolveFolderNames([]*imap.ListData{
			listed("INBOX", '/'), listed("Archive", '/'),
		}, cyrillic.wanted())
		if len(a) != 0 {
			t.Errorf("aliases = %v, want none", a)
		}
		for _, name := range []string{"Корзина", "Отправленные", "Черновики", "Спам"} {
			if s[name] == "" {
				t.Errorf("%s missing from skipped: %v", name, s)
			}
		}
	})

	t.Run("\\Noselect container is never chosen", func(t *testing.T) {
		// The configured name does not exist, so a mailbox has to be picked — and
		// the \Trash-marked container must lose to the real folder.
		a, _ := resolveFolderNames([]*imap.ListData{
			listed("INBOX", '/'),
			listed("Мусор/Корзина", '/', `\Trash`, `\Noselect`),
			listed("Удаленные", '/', `\Trash`),
		}, FolderNames{Trash: "Мусор"}.wanted())
		if a["Мусор"] != "Удаленные" {
			t.Errorf("Мусор → %q, want Удаленные (a \\Noselect container cannot hold mail)", a["Мусор"])
		}
	})

	t.Run("ambiguous role resolves to the shallowest and is reported", func(t *testing.T) {
		a, s := resolveFolderNames([]*imap.ListData{
			listed("INBOX", '/'),
			listed("Old/Корзина", '/', `\Trash`),
			listed("Корзина2", '/', `\Trash`),
		}, cyrillic.wanted())
		if a["Корзина"] != "Корзина2" {
			t.Errorf("aliases = %v, want the shallow mailbox Корзина2", a)
		}
		if s["Корзина"] == "" {
			t.Errorf("an ambiguous role must still be reported, got %v", s)
		}
	})

	t.Run("attribute spelling is case-insensitive", func(t *testing.T) {
		a, _ := resolveFolderNames([]*imap.ListData{
			listed("INBOX", '/'), listed("inbx", '/'),
			listed("Wicked", '/', `\junk`), listed("inBOX", '/'),
		}, FolderNames{Spam: "Спам"}.wanted())
		if a["Спам"] != "Wicked" {
			t.Errorf("aliases = %v, want \\junk matched case-insensitively", a)
		}
	})

	t.Run("a name configured for two roles is left alone", func(t *testing.T) {
		a, _ := resolveFolderNames([]*imap.ListData{
			listed("INBOX", '/'), listed("X", '/', `\Trash`, `\Sent`),
		}, FolderNames{Trash: "X", Sent: "X"}.wanted())
		if len(a) != 0 {
			t.Errorf("aliases = %v, want none for an ambiguous configuration", a)
		}
	})

	t.Run("empty config does nothing", func(t *testing.T) {
		a, s := resolveFolderNames([]*imap.ListData{listed("Корзина", '/', `\Trash`)}, FolderNames{}.wanted())
		if len(a) != 0 || len(s) != 0 {
			t.Errorf("empty roles produced aliases=%v skipped=%v", a, s)
		}
	})
}
