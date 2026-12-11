package ui

import (
	"strings"
	"testing"

	"github.com/sspaeti/neomd/internal/imap"
)

const imageLinkBody = "[![Logo](https://cdn.example.com/logo.png \"101x37\")](https://example.com/feed?trk=1)\n\nRead [our blog](https://example.com/blog).\n"

func TestExtractLinks_ImageWrappedLinkUsesHref(t *testing.T) {
	links := extractLinks(imageLinkBody)
	want := []emailLink{
		{Text: "Logo", URL: "https://example.com/feed?trk=1"},
		{Text: "our blog", URL: "https://example.com/blog"},
	}
	if len(links) != len(want) {
		t.Fatalf("links = %+v, want %+v", links, want)
	}
	for i := range want {
		if links[i] != want[i] {
			t.Errorf("links[%d] = %+v, want %+v", i, links[i], want[i])
		}
	}
}

func TestExtractLinks_ImageWrappedLinkWithEmptyAlt(t *testing.T) {
	links := extractLinks("[![](https://cdn.example.com/a.png)](https://example.com/x)")
	if len(links) != 1 || links[0].URL != "https://example.com/x" {
		t.Fatalf("links = %+v, want the href only", links)
	}
}

func TestExtractLinks_PlainAndBracketedLinksUnchanged(t *testing.T) {
	links := extractLinks("[a](https://example.com/a) and [[b]](https://example.com/b)")
	if len(links) != 2 || links[0].Text != "a" || links[1].Text != "[b]" {
		t.Fatalf("links = %+v", links)
	}
}

func TestNumberLinks_ImageWrappedLinkGetsNumber(t *testing.T) {
	links := extractLinks(imageLinkBody)
	got := numberLinks(imageLinkBody, links)
	if !strings.Contains(got, "[![Logo](https://cdn.example.com/logo.png \"101x37\") [1]](https://example.com/feed?trk=1)") {
		t.Errorf("wrapped link not numbered:\n%s", got)
	}
	if !strings.Contains(got, "[our blog [2]](https://example.com/blog)") {
		t.Errorf("second link not numbered 2:\n%s", got)
	}
}

func TestReader_ImageWrappedLinkNumberedInView(t *testing.T) {
	links := extractLinks(imageLinkBody)
	vp := newReader(120, 40)
	e := &imap.Email{Subject: "S", From: "a@example.com", To: "b@example.com"}
	if err := loadEmailIntoReader(&vp, e, imageLinkBody, nil, imap.SpyPixelInfo{}, links, "dark", 120); err != nil {
		t.Fatal(err)
	}
	view := stripANSI(vp.View())
	if !strings.Contains(view, "[1]") || !strings.Contains(view, "our blog [2]") {
		t.Errorf("view lacks link numbers:\n%s", view)
	}
}
