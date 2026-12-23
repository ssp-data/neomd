package editor

import (
	"strings"
	"testing"
	"time"
)

func TestParseHeaders(t *testing.T) {
	tests := []struct {
		name                                       string
		input                                      string
		wantTo, wantCC, wantBCC, wantFrom, wantSub string
		wantBodyContains                           string // substring the body must contain
		wantBodyNotContains                        string // substring the body must NOT contain
	}{
		{
			name: "all fields present",
			input: "# [neomd: to: alice@example.com]\n" +
				"# [neomd: cc: bob@example.com]\n" +
				"# [neomd: bcc: secret@example.com]\n" +
				"# [neomd: from: Me <me@example.com>]\n" +
				"# [neomd: subject: Hello World]\n" +
				"\n" +
				"Body text here.\n",
			wantTo:              "alice@example.com",
			wantCC:              "bob@example.com",
			wantBCC:             "secret@example.com",
			wantFrom:            "Me <me@example.com>",
			wantSub:             "Hello World",
			wantBodyContains:    "Body text here.",
			wantBodyNotContains: "neomd:",
		},
		{
			name: "missing cc and bcc",
			input: "# [neomd: to: alice@example.com]\n" +
				"# [neomd: subject: Only To]\n" +
				"\n" +
				"Some body.\n",
			wantTo:  "alice@example.com",
			wantCC:  "",
			wantBCC: "",
			wantSub: "Only To",
		},
		{
			name: "body preserved with newlines and markdown",
			input: "# [neomd: to: x@y.com]\n" +
				"# [neomd: subject: MD test]\n" +
				"\n" +
				"## Heading\n" +
				"\n" +
				"- bullet one\n" +
				"- bullet two\n" +
				"\n" +
				"Paragraph with **bold**.\n",
			wantTo:           "x@y.com",
			wantSub:          "MD test",
			wantBodyContains: "## Heading",
		},
		{
			name:                "no headers at all",
			input:               "Just plain text\nwith multiple lines.\n",
			wantTo:              "",
			wantCC:              "",
			wantBCC:             "",
			wantSub:             "",
			wantBodyContains:    "Just plain text",
			wantBodyNotContains: "",
		},
		{
			name: "case insensitive keys",
			input: "# [neomd: To: upper@example.com]\n" +
				"# [neomd: Subject: Case Test]\n" +
				"\n" +
				"body\n",
			wantTo:  "upper@example.com",
			wantSub: "Case Test",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			to, cc, bcc, from, subject, body := ParseHeaders(tt.input)
			if to != tt.wantTo {
				t.Errorf("to = %q, want %q", to, tt.wantTo)
			}
			if cc != tt.wantCC {
				t.Errorf("cc = %q, want %q", cc, tt.wantCC)
			}
			if bcc != tt.wantBCC {
				t.Errorf("bcc = %q, want %q", bcc, tt.wantBCC)
			}
			if from != tt.wantFrom {
				t.Errorf("from = %q, want %q", from, tt.wantFrom)
			}
			if subject != tt.wantSub {
				t.Errorf("subject = %q, want %q", subject, tt.wantSub)
			}
			if tt.wantBodyContains != "" && !strings.Contains(body, tt.wantBodyContains) {
				t.Errorf("body missing %q, got:\n%s", tt.wantBodyContains, body)
			}
			if tt.wantBodyNotContains != "" && strings.Contains(body, tt.wantBodyNotContains) {
				t.Errorf("body should not contain %q, got:\n%s", tt.wantBodyNotContains, body)
			}
		})
	}
}

func TestParseHeadersIgnoresFencedCodeBlocks(t *testing.T) {
	const example = "# [neomd: to: other@example.com]\n"
	tests := []struct {
		name string
		body string
	}{
		{"after text", "Here is the format:\n\n```markdown\n" + example + "```\n"},
		{"body starts with a fence", "```markdown\n" + example + "```\n"},
		{"shorter fence inside a longer one", "Text\n\n````\n```\n" + example + "```\n````\n"},
		{"tildes inside backticks", "Text\n\n```\n~~~\n" + example + "```\n"},
		{"indented in a list", "- item\n\n    ```\n    " + example + "    ```\n"},
		{"CRLF", "```\r\n# [neomd: to: other@example.com]\r\n```\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := ParseHeadersStrict("# [neomd: to: alice@example.com]\n" + tt.body)
			if p.To != "alice@example.com" {
				t.Errorf("To = %q, want alice@example.com", p.To)
			}
			// The last newline is not kept.
			if want := strings.TrimSuffix(tt.body, "\n"); p.Body != want {
				t.Errorf("Body = %q, want %q", p.Body, want)
			}
			if len(p.InvalidLines) != 0 {
				t.Errorf("InvalidLines = %v, want none", p.InvalidLines)
			}
		})
	}

	// Outside a fence a misplaced header is still reported.
	for _, body := range []string{"```\ncode\n```\n" + example, "```code``` inline\n" + example} {
		p := ParseHeadersStrict("# [neomd: to: alice@example.com]\n" + body)
		if len(p.InvalidLines) != 1 {
			t.Errorf("body %q: InvalidLines = %v, want one", body, p.InvalidLines)
		}
	}
}

func TestPrelude(t *testing.T) {
	tests := []struct {
		name              string
		to, cc, bcc, from string
		subject           string
		signature         string
		wantHas           []string // substrings that must appear
		wantNot           []string // substrings that must NOT appear
	}{
		{
			name:    "basic without cc or sig",
			to:      "alice@example.com",
			subject: "Greetings",
			wantHas: []string{
				"# [neomd: to: alice@example.com]",
				"# [neomd: subject: Greetings]",
			},
			wantNot: []string{"# [neomd: cc:", "# [neomd: bcc:", "# [neomd: from:", "--  \n"},
		},
		{
			name:    "with cc",
			to:      "alice@example.com",
			cc:      "bob@example.com",
			subject: "Team",
			wantHas: []string{
				"# [neomd: to: alice@example.com]",
				"# [neomd: cc: bob@example.com]",
				"# [neomd: subject: Team]",
			},
		},
		{
			name:    "with bcc and from",
			to:      "alice@example.com",
			bcc:     "secret@example.com",
			from:    "Me <me@example.com>",
			subject: "Private",
			wantHas: []string{
				"# [neomd: bcc: secret@example.com]",
				"# [neomd: from: Me <me@example.com>]",
			},
		},
		{
			name:      "with signature",
			to:        "a@b.com",
			subject:   "Sig test",
			signature: "Best,\nAlice",
			wantHas:   []string{"--  \n", "Best,\nAlice"},
		},
		{
			name:    "without signature",
			to:      "a@b.com",
			subject: "No sig",
			wantNot: []string{"--  \n"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Prelude(tt.to, tt.cc, tt.bcc, tt.from, tt.subject, tt.signature)
			for _, want := range tt.wantHas {
				if !strings.Contains(got, want) {
					t.Errorf("Prelude missing %q, got:\n%s", want, got)
				}
			}
			for _, notWant := range tt.wantNot {
				if strings.Contains(got, notWant) {
					t.Errorf("Prelude should not contain %q, got:\n%s", notWant, got)
				}
			}
		})
	}
}

func TestReplyPrelude(t *testing.T) {
	result := ReplyPrelude(
		"alice@example.com",
		"",
		"Re: Hello",
		"",
		"Bob Smith",
		time.Time{},
		"Line one\nLine two",
	)

	// Each original body line must be quoted with "> " prefix.
	if !strings.Contains(result, "> Line one") {
		t.Errorf("missing quoted line one, got:\n%s", result)
	}
	if !strings.Contains(result, "> Line two") {
		t.Errorf("missing quoted line two, got:\n%s", result)
	}

	// Attribution line includes original sender name; with a zero date it
	// falls back to the plain "wrote:" form.
	if !strings.Contains(result, "**Bob Smith** wrote:") {
		t.Errorf("missing attribution line, got:\n%s", result)
	}
}

func TestReplyPreludeIncludesDate(t *testing.T) {
	date := time.Date(2026, time.September, 28, 13, 29, 0, 0, time.UTC)
	result := ReplyPrelude("bob@x.com", "", "Re: Hello", "", "Bob Smith <bob@x.com>", date, "body")
	want := "> **Bob Smith <bob@x.com>** wrote on 28 Sep 2026 at 13:29:"
	if !strings.Contains(result, want) {
		t.Errorf("missing dated attribution %q, got:\n%s", want, result)
	}
}

func TestReactionBodyIncludesDate(t *testing.T) {
	date := time.Date(2026, time.September, 28, 13, 29, 0, 0, time.UTC)
	result := ReactionBody("👍", "Simon", "Bob Smith <bob@x.com>", date, "body")
	want := "> **Bob Smith <bob@x.com>** wrote on 28 Sep 2026 at 13:29:"
	if !strings.Contains(result, want) {
		t.Errorf("missing dated attribution %q, got:\n%s", want, result)
	}
	if !strings.Contains(ReactionBody("👍", "Simon", "Bob", time.Time{}, "body"), "> **Bob** wrote:") {
		t.Errorf("zero date should fall back to plain wrote:")
	}
}

func TestForwardPrelude(t *testing.T) {
	t.Run("adds Fwd prefix", func(t *testing.T) {
		result := ForwardPrelude("Hello", "", "Alice", "2024-01-01", "bob@x.com", "body")
		if !strings.Contains(result, "Fwd: Hello") {
			t.Errorf("expected Fwd: prefix, got:\n%s", result)
		}
	})

	t.Run("no double Fwd prefix", func(t *testing.T) {
		result := ForwardPrelude("Fwd: Hello", "", "Alice", "2024-01-01", "bob@x.com", "body")
		if strings.Contains(result, "Fwd: Fwd:") {
			t.Errorf("got double Fwd: prefix:\n%s", result)
		}
	})

	t.Run("case insensitive fwd check", func(t *testing.T) {
		result := ForwardPrelude("fwd: Hello", "", "Alice", "2024-01-01", "bob@x.com", "body")
		if strings.Contains(strings.ToLower(result), "fwd: fwd:") {
			t.Errorf("got double fwd: prefix:\n%s", result)
		}
	})

	t.Run("to field empty", func(t *testing.T) {
		result := ForwardPrelude("Hello", "", "Alice", "2024-01-01", "bob@x.com", "body")
		if !strings.Contains(result, "# [neomd: to: ]") {
			t.Errorf("to field should be empty, got:\n%s", result)
		}
	})

	t.Run("includes forward header block and body", func(t *testing.T) {
		result := ForwardPrelude("Hello", "", "Alice", "2024-01-01", "bob@x.com", "original text")
		if !strings.Contains(result, "---------- Forwarded message ----------") {
			t.Errorf("missing forward header block, got:\n%s", result)
		}
		if !strings.Contains(result, "From: Alice") {
			t.Errorf("missing From in forward header, got:\n%s", result)
		}
		if !strings.Contains(result, "> original text") {
			t.Errorf("missing quoted original body, got:\n%s", result)
		}
	})
}

func TestPreludeParseHeadersRoundTrip(t *testing.T) {
	tests := []struct {
		name              string
		to, cc, bcc, from string
		subject           string
	}{
		{
			name:    "to and subject only",
			to:      "alice@example.com",
			subject: "Round trip test",
		},
		{
			name:    "to cc and subject",
			to:      "alice@example.com",
			cc:      "bob@example.com",
			subject: "With CC",
		},
		{
			name:    "with bcc and from",
			to:      "alice@example.com",
			bcc:     "secret@example.com",
			from:    "Me <me@example.com>",
			subject: "With hidden recipients",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prelude := Prelude(tt.to, tt.cc, tt.bcc, tt.from, tt.subject, "")
			gotTo, gotCC, gotBCC, gotFrom, gotSubject, _ := ParseHeaders(prelude)
			if gotTo != tt.to {
				t.Errorf("round-trip to = %q, want %q", gotTo, tt.to)
			}
			if gotCC != tt.cc {
				t.Errorf("round-trip cc = %q, want %q", gotCC, tt.cc)
			}
			if gotBCC != tt.bcc {
				t.Errorf("round-trip bcc = %q, want %q", gotBCC, tt.bcc)
			}
			if gotFrom != tt.from {
				t.Errorf("round-trip from = %q, want %q", gotFrom, tt.from)
			}
			if gotSubject != tt.subject {
				t.Errorf("round-trip subject = %q, want %q", gotSubject, tt.subject)
			}
		})
	}
}

func TestCommand_SplitsEditorArguments(t *testing.T) {
	t.Setenv("EDITOR", "nvim --clean")
	cmd := Command("/tmp/x.md")
	want := []string{"nvim", "--clean", "/tmp/x.md"}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Args = %q, want %q", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Errorf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
}

func TestCommand_DefaultsToNvim(t *testing.T) {
	t.Setenv("EDITOR", "")
	cmd := Command("-R", "/tmp/x.md")
	if len(cmd.Args) != 3 || cmd.Args[0] != "nvim" || cmd.Args[1] != "-R" || cmd.Args[2] != "/tmp/x.md" {
		t.Errorf("Args = %q", cmd.Args)
	}
}

func TestCommand_QuotedEditorGoesThroughShell(t *testing.T) {
	// Quotes and other shell syntax cannot be split by hand; defer to sh like git.
	t.Setenv("EDITOR", `nvim -u "my conf.lua"`)
	cmd := Command("/tmp/x.md")
	want := []string{"sh", "-c", `nvim -u "my conf.lua" "$@"`, "editor", "/tmp/x.md"}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Args = %q, want %q", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Errorf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
}

// TestPreludeFromFirst pins the header order: from leads (matching the
// pre-send screen), then to, cc, bcc, subject.
func TestPreludeFromFirst(t *testing.T) {
	got := Prelude("a@x.com", "c@x.com", "b@x.com", "Me <me@x.com>", "Hi", "")
	want := "# [neomd: from: Me <me@x.com>]\n" +
		"# [neomd: to: a@x.com]\n" +
		"# [neomd: cc: c@x.com]\n" +
		"# [neomd: bcc: b@x.com]\n" +
		"# [neomd: subject: Hi]\n\n"
	if got != want {
		t.Errorf("Prelude order:\ngot  %q\nwant %q", got, want)
	}
	// Without from, to stays first.
	if got := Prelude("a@x.com", "", "", "", "Hi", ""); !strings.HasPrefix(got, "# [neomd: to: a@x.com]\n") {
		t.Errorf("no-from prelude should start with to: %q", got)
	}
}

func TestParseHeadersStrict(t *testing.T) {
	t.Run("empty header value without trailing space is stripped cleanly", func(t *testing.T) {
		raw := "# [neomd: to: alice@example.com]\n# [neomd: cc:]\n# [neomd: bcc: ]\n# [neomd: subject: Hi]\n\nHello\n"
		p := ParseHeadersStrict(raw)
		if len(p.InvalidLines) != 0 {
			t.Fatalf("unexpected invalid lines: %+v", p.InvalidLines)
		}
		if p.To != "alice@example.com" || p.CC != "" || p.BCC != "" || p.Subject != "Hi" {
			t.Errorf("parsed = %+v", p)
		}
		if strings.Contains(p.Body, "neomd:") {
			t.Errorf("header leaked into body: %q", p.Body)
		}
	})

	t.Run("multiple cc lines are comma-joined", func(t *testing.T) {
		raw := "# [neomd: to: a@x.com]\n# [neomd: cc: b@x.com]\n# [neomd: cc: c@x.com]\n# [neomd: subject: Hi]\n\nBody\n"
		p := ParseHeadersStrict(raw)
		if len(p.InvalidLines) != 0 {
			t.Fatalf("unexpected invalid lines: %+v", p.InvalidLines)
		}
		if p.CC != "b@x.com, c@x.com" {
			t.Errorf("CC = %q, want %q", p.CC, "b@x.com, c@x.com")
		}
	})

	t.Run("unknown key and missing bracket recorded in InvalidLines and stripped from body", func(t *testing.T) {
		raw := "# [neomd: to: a@x.com]\n# [neomd: ccc: b@x.com]\n# [neomd: bcc: c@x.com\n# [neomd: subject: Hi]\n\nReal body\n"
		p := ParseHeadersStrict(raw)
		if len(p.InvalidLines) != 2 {
			t.Fatalf("InvalidLines = %+v, want 2 entries", p.InvalidLines)
		}
		if !strings.Contains(p.InvalidLines[0].Reason, `unknown header "ccc"`) {
			t.Errorf("first error = %+v", p.InvalidLines[0])
		}
		if !strings.Contains(p.InvalidLines[1].Reason, "missing closing ']'") {
			t.Errorf("second error = %+v", p.InvalidLines[1])
		}
		if strings.Contains(p.Body, "ccc:") || strings.Contains(p.Body, "c@x.com") {
			t.Errorf("invalid header line leaked into body: %q", p.Body)
		}
		if !strings.Contains(p.Body, "Real body") {
			t.Errorf("body lost: %q", p.Body)
		}
	})

	t.Run("neomd-like line inside email body is ignored", func(t *testing.T) {
		raw := "# [neomd: to: real@example.com]\n# [neomd: subject: Docs]\n\nHere is an example:\n```markdown\n# [neomd: to: fake@example.com]\n# [neomd: typo: x]\n```\n"
		p := ParseHeadersStrict(raw)
		if len(p.InvalidLines) != 0 {
			t.Fatalf("body code block must not trigger invalid headers: %+v", p.InvalidLines)
		}
		if p.To != "real@example.com" {
			t.Errorf("body code block overwrote To: %q", p.To)
		}
		if !strings.Contains(p.Body, "# [neomd: to: fake@example.com]") {
			t.Errorf("body code block was stripped: %q", p.Body)
		}
	})

	t.Run("duplicate from or subject flagged", func(t *testing.T) {
		raw := "# [neomd: from: a@x.com]\n# [neomd: from: b@x.com]\n# [neomd: to: c@x.com]\n# [neomd: subject: One]\n# [neomd: subject: Two]\n\nBody\n"
		p := ParseHeadersStrict(raw)
		if len(p.InvalidLines) != 2 {
			t.Fatalf("InvalidLines = %+v, want 2", p.InvalidLines)
		}
	})
}

func TestReplyAndForwardPreludeWithBCC(t *testing.T) {
	rep := ReplyPreludeWithBCC("a@x.com", "c@x.com", "archive@x.com", "Re: Hi", "Me <me@x.com>", "Alice", time.Time{}, "hello")
	if !strings.Contains(rep, "# [neomd: bcc: archive@x.com]\n") {
		t.Errorf("ReplyPreludeWithBCC missing bcc line:\n%s", rep)
	}
	fwd := ForwardPreludeWithBCC("archive@x.com", "Hi", "Me <me@x.com>", "Alice", "2026-01-01", "me@x.com", "hello")
	if !strings.Contains(fwd, "# [neomd: bcc: archive@x.com]\n") {
		t.Errorf("ForwardPreludeWithBCC missing bcc line:\n%s", fwd)
	}
}

func TestParseHeadersStrict_MisplacedHeaderBelowBody(t *testing.T) {
	t.Run("header line below body is flagged and stripped to prevent leak", func(t *testing.T) {
		raw := "# [neomd: to: alice@example.com]\n# [neomd: subject: Hi]\n\nHello Alice,\n\n# [neomd: bcc: secret@example.com]\n# [neomd: cc: boss@example.com]\n"
		p := ParseHeadersStrict(raw)
		if p.CC != "" || p.BCC != "" {
			t.Errorf("misplaced headers must not be silently applied: cc=%q bcc=%q", p.CC, p.BCC)
		}
		if len(p.InvalidLines) != 2 {
			t.Fatalf("InvalidLines = %+v, want 2 misplaced headers", p.InvalidLines)
		}
		if !strings.Contains(p.InvalidLines[0].Reason, "top of the file") {
			t.Errorf("reason = %q, want mention of top of the file", p.InvalidLines[0].Reason)
		}
		if strings.Contains(p.Body, "secret@example.com") || strings.Contains(p.Body, "boss@example.com") {
			t.Errorf("misplaced header leaked into body:\n%s", p.Body)
		}
		if !strings.Contains(p.Body, "Hello Alice,") {
			t.Errorf("real body lost:\n%s", p.Body)
		}
	})

	t.Run("quoted reply and fenced code block examples stay intact", func(t *testing.T) {
		raw := "# [neomd: to: alice@example.com]\n# [neomd: subject: Docs]\n\n" +
			"Quoted example:\n> # [neomd: bcc: quoted@example.com]\n\n" +
			"```markdown\n# [neomd: cc: fenced@example.com]\n```\n\n" +
			"~~~\n# [neomd: to: tilde@example.com]\n~~~\n"
		p := ParseHeadersStrict(raw)
		if len(p.InvalidLines) != 0 {
			t.Fatalf("quoted/fenced lines must not be flagged: %+v", p.InvalidLines)
		}
		for _, want := range []string{"quoted@example.com", "fenced@example.com", "tilde@example.com"} {
			if !strings.Contains(p.Body, want) {
				t.Errorf("body lost %q:\n%s", want, p.Body)
			}
		}
	})
}
