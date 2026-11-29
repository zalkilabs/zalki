package termtext

import "testing"

func TestPlainQuotesWhatIsNotPrintable(t *testing.T) {
	for _, test := range []struct{ in, want string }{
		{"plain path", "plain path"},
		{"", ""},
		{"héllo 世界", "héllo 世界"},
		{"a\tb", `"a\tb"`},
		{"evil \x1b[31m", `"evil \x1b[31m"`},
		{"bad \xff byte", "bad \xff byte"}, // an invalid byte reads as U+FFFD, which is printable: unchanged as before the move
		{"line\nbreak", `"line\nbreak"`},
	} {
		if got := Plain(test.in); got != test.want {
			t.Errorf("Plain(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

func TestLinesKeepsLineBreaksAndQuotesEachLine(t *testing.T) {
	const in = "# demo\r\n./main.go:3:15: undefined: x\nevil \x1b[31m\n\ttabbed"
	const want = "# demo\n./main.go:3:15: undefined: x\n" + `"evil \x1b[31m"` + "\n" + `"\ttabbed"`
	if got := Lines(in); got != want {
		t.Fatalf("Lines = %q, want %q", got, want)
	}
	if got := Lines(""); got != "" {
		t.Fatalf("Lines of nothing = %q", got)
	}
}

func TestShellQuoteGivesOneShellWord(t *testing.T) {
	for _, test := range []struct{ in, want string }{
		{"/usr/local/bin/zalki", "/usr/local/bin/zalki"},
		{"a-b_c.d+e@f:g,h=i/j", "a-b_c.d+e@f:g,h=i/j"},
		{"", "''"},
		{"with space", "'with space'"},
		{"it's", `'it'"'"'s'`},
		{"$HOME;rm -rf", "'$HOME;rm -rf'"},
		{"new\nline", "'new\nline'"},
		{"日本", "'日本'"},
	} {
		if got := ShellQuote(test.in); got != test.want {
			t.Errorf("ShellQuote(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}
