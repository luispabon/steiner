package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseCLISetPath(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantSegs []string
		wantRHS  string
	}{
		{name: "plain", raw: "model.name=gpt-5", wantSegs: []string{"model", "name"}, wantRHS: "gpt-5"},
		{name: "single segment", raw: "verbose=true", wantSegs: []string{"verbose"}, wantRHS: "true"},
		{name: "empty rhs", raw: "model.name=", wantSegs: []string{"model", "name"}, wantRHS: ""},
		{name: "rhs keeps equals", raw: "a.b=c=d", wantSegs: []string{"a", "b"}, wantRHS: "c=d"},
		{name: "rhs keeps flow mapping", raw: `a.b={"x": [1, 2]}`, wantSegs: []string{"a", "b"}, wantRHS: `{"x": [1, 2]}`},
		{name: "rhs keeps dots and quotes", raw: `a.b=see "docs/x.md".`, wantSegs: []string{"a", "b"}, wantRHS: `see "docs/x.md".`},
		{name: "rhs keeps trailing space", raw: "a.b=value ", wantSegs: []string{"a", "b"}, wantRHS: "value "},
		{name: "rhs keeps leading space", raw: "a.b= value", wantSegs: []string{"a", "b"}, wantRHS: " value"},
		{name: "quoted with dot", raw: `"a.b"=v`, wantSegs: []string{"a.b"}, wantRHS: "v"},
		{name: "quoted with equals", raw: `a."b=c"=v`, wantSegs: []string{"a", "b=c"}, wantRHS: "v"},
		{name: "quoted escape", raw: `"a\"b"=v`, wantSegs: []string{`a"b`}, wantRHS: "v"},
		{name: "quoted newline escape", raw: `"a\nb"=v`, wantSegs: []string{"a\nb"}, wantRHS: "v"},
		{name: "empty quoted", raw: `""=v`, wantSegs: []string{""}, wantRHS: "v"},
		{name: "empty quoted mid path", raw: `a.""=v`, wantSegs: []string{"a", ""}, wantRHS: "v"},
		{name: "quoted bracket", raw: `"a[0]"=v`, wantSegs: []string{"a[0]"}, wantRHS: "v"},
		{name: "quoted space", raw: `"a b"=v`, wantSegs: []string{"a b"}, wantRHS: "v"},
		{name: "unicode bare", raw: "héllo.wörld=v", wantSegs: []string{"héllo", "wörld"}, wantRHS: "v"},
		{name: "backslash bare", raw: `a\b=v`, wantSegs: []string{`a\b`}, wantRHS: "v"},
		{name: "dash and underscore bare", raw: "providers.claude-subscription.api_key=v", wantSegs: []string{"providers", "claude-subscription", "api_key"}, wantRHS: "v"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			segs, rhs, err := parseCLISetPath(tc.raw)
			if err != nil {
				t.Fatalf("parseCLISetPath(%q) error = %v", tc.raw, err)
			}
			if !reflect.DeepEqual(segs, tc.wantSegs) {
				t.Errorf("segments = %#v, want %#v", segs, tc.wantSegs)
			}
			if rhs != tc.wantRHS {
				t.Errorf("rhs = %q, want %q", rhs, tc.wantRHS)
			}
		})
	}
}

func TestParseCLISetPathErrors(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantCategory cliSetPathErrorCategory
	}{
		{name: "empty input", raw: "", wantCategory: cliSetErrEmptySegment},
		{name: "leading equals", raw: "=v", wantCategory: cliSetErrEmptySegment},
		{name: "leading dot", raw: ".a=v", wantCategory: cliSetErrEmptySegment},
		{name: "double dot", raw: "a..b=v", wantCategory: cliSetErrEmptySegment},
		{name: "trailing dot", raw: "a.=v", wantCategory: cliSetErrEmptySegment},
		{name: "no equals", raw: "a.b", wantCategory: cliSetErrMissingEquals},
		{name: "quoted no equals", raw: `"a.b"`, wantCategory: cliSetErrMissingEquals},
		{name: "space in segment", raw: "a b=v", wantCategory: cliSetErrInvalidSegment},
		{name: "tab in segment", raw: "a\tb=v", wantCategory: cliSetErrInvalidSegment},
		{name: "control rune", raw: "a\x01b=v", wantCategory: cliSetErrInvalidSegment},
		{name: "double quote in segment", raw: `a"b=v`, wantCategory: cliSetErrInvalidSegment},
		{name: "single quote in segment", raw: `a'b=v`, wantCategory: cliSetErrInvalidSegment},
		{name: "open bracket in segment", raw: "a[0]=v", wantCategory: cliSetErrInvalidSegment},
		{name: "close bracket in segment", raw: "a]b=v", wantCategory: cliSetErrInvalidSegment},
		{name: "invalid utf8", raw: "a\xffb=v", wantCategory: cliSetErrInvalidSegment},
		{name: "unterminated quote", raw: `"a=v`, wantCategory: cliSetErrUnterminatedQuote},
		{name: "unterminated quote with escape", raw: `"a\"=v`, wantCategory: cliSetErrUnterminatedQuote},
		{name: "invalid escape", raw: `"a\qb"=v`, wantCategory: cliSetErrInvalidQuote},
		{name: "invalid utf8 in quote", raw: "\"\xfftok\"=v", wantCategory: cliSetErrInvalidQuote},
		{name: "truncated rune in quote", raw: "\"\xc3\"=v", wantCategory: cliSetErrInvalidQuote},
		{name: "raw newline in quote", raw: "\"a\nb\"=v", wantCategory: cliSetErrInvalidQuote},
		{name: "text after quote", raw: `"a"b=v`, wantCategory: cliSetErrTrailingText},
		{name: "space after quote", raw: `"a" =v`, wantCategory: cliSetErrTrailingText},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			segs, rhs, err := parseCLISetPath(tc.raw)
			if err == nil {
				t.Fatalf("parseCLISetPath(%q) = %#v, %q; want error", tc.raw, segs, rhs)
			}
			var pathErr *cliSetPathError
			if !errors.As(err, &pathErr) {
				t.Fatalf("error type = %T, want *cliSetPathError", err)
			}
			if pathErr.category != tc.wantCategory {
				t.Errorf("category = %q, want %q", pathErr.category, tc.wantCategory)
			}
			if unwrapped := errors.Unwrap(err); unwrapped != nil {
				t.Errorf("errors.Unwrap(err) = %v, want nil", unwrapped)
			}
			if segs != nil || rhs != "" {
				t.Errorf("parse result on error = %#v, %q; want nil, empty", segs, rhs)
			}
		})
	}
}

func TestParseCLISetPathErrorMessage(t *testing.T) {
	_, _, err := parseCLISetPath("a.b")
	if err == nil {
		t.Fatal("expected error")
	}
	if got, want := err.Error(), "invalid assignment: missing '='"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}

// TestParseCLISetPathQuotedInvalidUTF8 pins that invalid UTF-8 in a quoted
// segment is rejected instead of rewritten to U+FFFD, which would merge
// distinct raw keys.
func TestParseCLISetPathQuotedInvalidUTF8(t *testing.T) {
	if _, _, err := parseCLISetPath("\"\xfftok\"=v"); err == nil {
		t.Fatal("quoted invalid UTF-8 accepted")
	}
	segs, rhs, err := parseCLISetPath(`"\ufffdtok"=v`)
	if err != nil {
		t.Fatalf("parseCLISetPath unit test escaped U+FFFD error = %v", err)
	}
	if want := []string{"\uFFFDtok"}; !reflect.DeepEqual(segs, want) || rhs != "v" {
		t.Errorf("escaped U+FFFD = %#v, %q; want %#v, %q", segs, rhs, want, "v")
	}
}

// TestParseCLISetPathErrorsDoNotLeakValue pins that a failed assignment reports
// only its category. The dangerous case is a missing '=': the whole argument may
// be a pasted credential that parses as a dotted path.
func TestParseCLISetPathErrorsDoNotLeakValue(t *testing.T) {
	const secret = "sk-live-secret-value"
	tests := []string{
		secret,
		"sk-live.abc.def",
		`"` + secret + `"`,
		`"` + secret,
		`a."b=` + secret + `"`,
		"api key=" + secret,
		"providers.openai.api_key.=" + secret,
		`providers.["openai"].api_key=` + secret,
		`providers."openai.api_key=` + secret,
		"providers..managed=" + secret,
	}
	for _, raw := range tests {
		_, _, err := parseCLISetPath(raw)
		if err == nil {
			t.Fatalf("parseCLISetPath(%q) returned no error", raw)
		}
		var pathErr *cliSetPathError
		if !errors.As(err, &pathErr) {
			t.Fatalf("error type = %T, want *cliSetPathError", err)
		}
		msg := err.Error()
		if want := "invalid assignment: " + string(pathErr.category); msg != want {
			t.Errorf("error = %q, want %q", msg, want)
		}
		if strings.Contains(msg, secret) {
			t.Errorf("error %q leaks the raw argument", msg)
		}
		if strings.ContainsAny(msg, "\n\x1b") {
			t.Errorf("error %q contains a raw control character", msg)
		}
	}
}

func TestRenderCLISetPath(t *testing.T) {
	tests := []struct {
		name string
		segs []string
		want string
	}{
		{name: "nil", segs: nil, want: ""},
		{name: "plain", segs: []string{"model", "name"}, want: "model.name"},
		{name: "empty segment", segs: []string{""}, want: `""`},
		{name: "empty segment mid path", segs: []string{"a", "", "b"}, want: `a."".b`},
		{name: "dot", segs: []string{"a.b"}, want: `"a.b"`},
		{name: "equals", segs: []string{"a=b"}, want: `"a=b"`},
		{name: "brackets", segs: []string{"a[0]"}, want: `"a[0]"`},
		{name: "space", segs: []string{"a b"}, want: `"a b"`},
		{name: "tab", segs: []string{"a\tb"}, want: `"a\tb"`},
		{name: "newline", segs: []string{"a\nb"}, want: `"a\nb"`},
		{name: "double quote", segs: []string{`a"b`}, want: `"a\"b"`},
		{name: "single quote", segs: []string{"a'b"}, want: `"a'b"`},
		{name: "control rune", segs: []string{"a\x1bb"}, want: `"a\x1bb"`},
		{name: "invalid utf8", segs: []string{"a\xffb"}, want: `"a\xffb"`},
		{name: "backslash", segs: []string{`a\b`}, want: `a\b`},
		{name: "unicode", segs: []string{"héllo", "wörld"}, want: "héllo.wörld"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderCLISetPath(tc.segs); got != tc.want {
				t.Errorf("renderCLISetPath(%#v) = %q, want %q", tc.segs, got, tc.want)
			}
		})
	}
}

// TestCLISetPathRoundTrip pins that a rendered path parses back to the same
// segments and that the right-hand side survives unchanged.
func TestCLISetPathRoundTrip(t *testing.T) {
	tests := []struct {
		segs []string
		rhs  string
	}{
		{segs: []string{"model", "name"}, rhs: "gpt-5"},
		{segs: []string{""}, rhs: "v"},
		{segs: []string{"a", "", "b"}, rhs: "v"},
		{segs: []string{"a.b"}, rhs: "c=d"},
		{segs: []string{"a=b"}, rhs: `{"x": [1, 2]}`},
		{segs: []string{"a[0]"}, rhs: " "},
		{segs: []string{"a b"}, rhs: "value "},
		{segs: []string{"a\tb"}, rhs: "v"},
		{segs: []string{"a\nb"}, rhs: "v"},
		{segs: []string{`a"b`}, rhs: "v"},
		{segs: []string{"a'b"}, rhs: "v"},
		{segs: []string{"a\x1bb"}, rhs: "v"},
		{segs: []string{"a\xffb"}, rhs: "v"},
		{segs: []string{`a\b`}, rhs: "v"},
		{segs: []string{"héllo", "wörld"}, rhs: "v"},
	}
	for _, tc := range tests {
		raw := renderCLISetPath(tc.segs) + "=" + tc.rhs
		segs, rhs, err := parseCLISetPath(raw)
		if err != nil {
			t.Errorf("parseCLISetPath(%q) error = %v", raw, err)
			continue
		}
		if !reflect.DeepEqual(segs, tc.segs) {
			t.Errorf("parseCLISetPath(%q) segments = %#v, want %#v", raw, segs, tc.segs)
		}
		if rhs != tc.rhs {
			t.Errorf("parseCLISetPath(%q) rhs = %q, want %q", raw, rhs, tc.rhs)
		}
	}
}
