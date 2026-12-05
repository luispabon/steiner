package config

import (
	"errors"
	"reflect"
	"strconv"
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
		{name: "escaped invalid utf8", raw: `"\xff"=v`, wantCategory: cliSetErrInvalidQuote},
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

// TestParseCLISetQuotedEscapedInvalidUTF8 pins that an escape producing an
// invalid byte is a path syntax failure, not a later YAML failure.
func TestParseCLISetQuotedEscapedInvalidUTF8(t *testing.T) {
	got, err := parseCLISet(`providers."\xff".base_url=x`)
	if err == nil {
		t.Fatalf("parseCLISet accepted escaped invalid UTF-8: %#v", got)
	}
	if !reflect.DeepEqual(got, cliSetPatch{}) {
		t.Errorf("result = %#v, want zero", got)
	}
	var pathErr *cliSetPathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("error type = %T, want *cliSetPathError", err)
	}
	if pathErr.category != cliSetErrInvalidQuote {
		t.Errorf("category = %q, want %q", pathErr.category, cliSetErrInvalidQuote)
	}
	var valueErr *cliSetValueError
	if errors.As(err, &valueErr) {
		t.Errorf("error type = *cliSetValueError, want *cliSetPathError only")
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
		// Invalid UTF-8 is rejected by the scanner, so it cannot round-trip.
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

func TestParseCLISet(t *testing.T) {
	tests := []struct {
		name  string
		raw   string
		path  string
		check func(t *testing.T, p configPatch)
	}{
		{
			name: "bool",
			raw:  "sandbox.enabled=false",
			path: "sandbox.enabled",
			check: func(t *testing.T, p configPatch) {
				if p.Sandbox == nil {
					t.Fatal("sandbox patch is nil")
				}
				checkCLISetBool(t, "sandbox.enabled", p.Sandbox.Enabled, false)
			},
		},
		{
			name: "quoted string",
			raw:  `providers.openai.base_url="https://example.com/v1"`,
			path: "providers.openai.base_url",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.openai.base_url", cliSetProvider(t, p, "openai").BaseURL, "https://example.com/v1")
			},
		},
		{
			name: "empty string",
			raw:  `models.definitions.gpt.prompt_suffix=""`,
			path: "models.definitions.gpt.prompt_suffix",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "models.definitions.gpt.prompt_suffix", cliSetModel(t, p).PromptSuffix, "")
			},
		},
		{
			name: "comma list",
			raw:  `sandbox.env_passthrough=["A,B", C]`,
			path: "sandbox.env_passthrough",
			check: func(t *testing.T, p configPatch) {
				if p.Sandbox == nil {
					t.Fatal("sandbox patch is nil")
				}
				checkCLISetStrings(t, "sandbox.env_passthrough", p.Sandbox.EnvPassthrough, []string{"A,B", "C"})
			},
		},
		{
			name: "list of objects",
			raw:  `sandbox.host_mounts=[{path: /tmp, mode: ro}, {path: /var/run, mode: rw}]`,
			path: "sandbox.host_mounts",
			check: func(t *testing.T, p configPatch) {
				if p.Sandbox == nil {
					t.Fatal("sandbox patch is nil")
				}
				want := []HostMount{{Path: "/tmp", Mode: "ro"}, {Path: "/var/run", Mode: "rw"}}
				if p.Sandbox.HostMounts == nil {
					t.Fatalf("sandbox.host_mounts = <nil>, want %#v", want)
				}
				if !reflect.DeepEqual(*p.Sandbox.HostMounts, want) {
					t.Errorf("sandbox.host_mounts = %#v, want %#v", *p.Sandbox.HostMounts, want)
				}
			},
		},
		{
			name: "map with nested null",
			raw:  `models.definitions.gpt.params={temperature: 0.2, note: null}`,
			path: "models.definitions.gpt.params",
			check: func(t *testing.T, p configPatch) {
				want := map[string]any{"temperature": 0.2, "note": nil}
				got := cliSetModel(t, p).Params
				if got == nil {
					t.Fatalf("models.definitions.gpt.params = <nil>, want %#v", want)
				}
				if !reflect.DeepEqual(*got, want) {
					t.Errorf("models.definitions.gpt.params = %#v, want %#v", *got, want)
				}
			},
		},
		{
			name: "quoted hash",
			raw:  `models.definitions.gpt.prompt_suffix="a # not a comment"`,
			path: "models.definitions.gpt.prompt_suffix",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "prompt_suffix", cliSetModel(t, p).PromptSuffix, "a # not a comment")
			},
		},
		{
			name: "equals literal",
			raw:  `models.definitions.gpt.prompt_suffix=a=b`,
			path: "models.definitions.gpt.prompt_suffix",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "prompt_suffix", cliSetModel(t, p).PromptSuffix, "a=b")
			},
		},
		{
			name: "quoted null string",
			raw:  `models.definitions.gpt.prompt_suffix="null"`,
			path: "models.definitions.gpt.prompt_suffix",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "prompt_suffix", cliSetModel(t, p).PromptSuffix, "null")
			},
		},
		{
			name: "literal block hash",
			raw:  "models.definitions.gpt.prompt_suffix=|\n  a # literal\n",
			path: "models.definitions.gpt.prompt_suffix",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "prompt_suffix", cliSetModel(t, p).PromptSuffix, "a # literal\n")
			},
		},
		{
			name: "tagged null string",
			raw:  `models.definitions.gpt.prompt_suffix=!!str null`,
			path: "models.definitions.gpt.prompt_suffix",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "prompt_suffix", cliSetModel(t, p).PromptSuffix, "null")
			},
		},
		{
			name: "anchored string",
			raw:  `providers.openai.base_url=&a https://example.com/v1`,
			path: "providers.openai.base_url",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.openai.base_url", cliSetProvider(t, p, "openai").BaseURL, "https://example.com/v1")
			},
		},
		{
			name: "yaml alias",
			raw:  "sandbox.env_passthrough=[&a A, *a]",
			path: "sandbox.env_passthrough",
			check: func(t *testing.T, p configPatch) {
				if p.Sandbox == nil {
					t.Fatal("sandbox patch is nil")
				}
				checkCLISetStrings(t, "sandbox.env_passthrough", p.Sandbox.EnvPassthrough, []string{"A", "A"})
			},
		},
		{
			name: "dotted map key",
			raw:  `models.definitions.gpt.params."a.b"=1`,
			path: `models.definitions.gpt.params."a.b"`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetOne(t, `params["a.b"]`, cliSetParams(t, p)["a.b"])
			},
		},
		{
			name: "space map key",
			raw:  `models.definitions.gpt.params."a b"=1`,
			path: `models.definitions.gpt.params."a b"`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetOne(t, `params["a b"]`, cliSetParams(t, p)["a b"])
			},
		},
		{
			name: "empty map key",
			raw:  `models.definitions.gpt.params.""=1`,
			path: `models.definitions.gpt.params.""`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetOne(t, `params[""]`, cliSetParams(t, p)[""])
			},
		},
		{
			name: "scalar-looking map key",
			raw:  `models.definitions.gpt.params.true=1`,
			path: "models.definitions.gpt.params.true",
			check: func(t *testing.T, p configPatch) {
				checkCLISetOne(t, `params["true"]`, cliSetParams(t, p)["true"])
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCLISet(tc.raw)
			if err != nil {
				t.Fatalf("parseCLISet(%q) error = %v", tc.raw, err)
			}
			segs, _, err := parseCLISetPath(tc.raw)
			if err != nil {
				t.Fatalf("parseCLISetPath(%q) error = %v", tc.raw, err)
			}
			if want := renderCLISetPath(segs); got.path != want {
				t.Errorf("path = %q, want rendered %q", got.path, want)
			}
			if got.path != tc.path {
				t.Errorf("path = %q, want %q", got.path, tc.path)
			}
			tc.check(t, got.patch)
		})
	}
}

func TestParseCLISetErrors(t *testing.T) {
	const secret = "sk-live-secret-value"
	tests := []struct {
		name     string
		raw      string
		path     string
		category cliSetValueErrorCategory
		leak     string
	}{
		{name: "empty rhs", raw: "sandbox.enabled=", path: "sandbox.enabled", category: cliSetValueErrMissingValue},
		{name: "space rhs", raw: "sandbox.enabled=   ", path: "sandbox.enabled", category: cliSetValueErrMissingValue},
		{name: "null", raw: "sandbox.enabled=null", path: "sandbox.enabled", category: cliSetValueErrNullValue},
		{name: "tilde null", raw: "sandbox.enabled=~", path: "sandbox.enabled", category: cliSetValueErrNullValue},
		{name: "tagged null", raw: "sandbox.enabled=!!null null", path: "sandbox.enabled", category: cliSetValueErrNullValue},
		{name: "anchored null", raw: "sandbox.enabled=&a null", path: "sandbox.enabled", category: cliSetValueErrNullValue},
		{name: "line comment", raw: "sandbox.enabled=false # keep", path: "sandbox.enabled", category: cliSetValueErrComment},
		{name: "head comment", raw: "sandbox.enabled=# keep\nfalse", path: "sandbox.enabled", category: cliSetValueErrComment},
		{name: "child comment", raw: "sandbox.host_mounts=[{path: /tmp, mode: ro} # keep\n]", path: "sandbox.host_mounts", category: cliSetValueErrComment},
		{name: "foot comment", raw: "sandbox.env_passthrough=[A, B]\n# keep", path: "sandbox.env_passthrough", category: cliSetValueErrComment},
		{name: "document comment", raw: "sandbox.enabled=--- # keep\nfalse", path: "sandbox.enabled", category: cliSetValueErrComment},
		{name: "multiple documents", raw: "providers.openai.base_url=\"a\"\n---\n\"b\"", path: "providers.openai.base_url", category: cliSetValueErrMultipleDocuments},
		{name: "malformed flow sequence", raw: "sandbox.enabled=[", path: "sandbox.enabled", category: cliSetValueErrMalformedYAML},
		{name: "malformed flow mapping", raw: "sandbox.host_mounts=[{path: /tmp, mode: [}]", path: "sandbox.host_mounts", category: cliSetValueErrMalformedYAML},
		{name: "unknown top-level key", raw: "nope=1", path: "nope", category: cliSetValueErrUnknownKey},
		{name: "unknown nested key", raw: "sandbox.nope=true", path: "sandbox.nope", category: cliSetValueErrUnknownKey},
		{name: "unknown rhs key", raw: `sandbox={"` + secret + `": true}`, path: "sandbox", category: cliSetValueErrUnknownKey, leak: secret},
		{name: "quoted bool", raw: `sandbox.enabled="false"`, path: "sandbox.enabled", category: cliSetValueErrSchemaMismatch, leak: "false"},
		{name: "non-integer", raw: "tui.fps=abc", path: "tui.fps", category: cliSetValueErrSchemaMismatch, leak: "abc"},
		{name: "invalid duration", raw: "limits.model_call_timeout=nope", path: "limits.model_call_timeout", category: cliSetValueErrSchemaMismatch, leak: "nope"},
		{name: "scalar for list", raw: "sandbox.env_passthrough=5", path: "sandbox.env_passthrough", category: cliSetValueErrSchemaMismatch},
		{name: "quoted path unknown key", raw: `tui."fps x"=1`, path: `tui."fps x"`, category: cliSetValueErrUnknownKey},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCLISet(tc.raw)
			if err == nil {
				t.Fatalf("parseCLISet(%q) = %#v; want error", tc.raw, got)
			}
			if !reflect.DeepEqual(got, cliSetPatch{}) {
				t.Errorf("parse result on error = %#v, want zero", got)
			}
			var valueErr *cliSetValueError
			if !errors.As(err, &valueErr) {
				t.Fatalf("error type = %T, want *cliSetValueError", err)
			}
			if valueErr.category != tc.category {
				t.Errorf("category = %q, want %q", valueErr.category, tc.category)
			}
			if valueErr.path != tc.path {
				t.Errorf("path = %q, want %q", valueErr.path, tc.path)
			}
			if unwrapped := errors.Unwrap(err); unwrapped != nil {
				t.Errorf("errors.Unwrap(err) = %v, want nil", unwrapped)
			}
			wantMsg := "invalid set value for " + strconv.Quote(tc.path) + ": " + string(tc.category)
			if msg := err.Error(); msg != wantMsg {
				t.Errorf("error = %q, want %q", msg, wantMsg)
			}
			msg := err.Error()
			if strings.ContainsAny(msg, "\n\x1b") {
				t.Errorf("error %q contains a raw control character", msg)
			}
			if tc.leak != "" && strings.Contains(msg, tc.leak) {
				t.Errorf("error %q leaks the right-hand side %q", msg, tc.leak)
			}
		})
	}
}

// TestParseCLISetScannerError pins that a path scanner failure passes through
// unchanged: no value error, no path, and no echo of the raw argument.
func TestParseCLISetScannerError(t *testing.T) {
	const secret = "sk-live-secret-value"
	got, err := parseCLISet("providers.openai.api_key" + secret)
	if err == nil {
		t.Fatal("expected error")
	}
	if !reflect.DeepEqual(got, cliSetPatch{}) {
		t.Errorf("result = %#v, want zero", got)
	}
	var pathErr *cliSetPathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("error type = %T, want *cliSetPathError", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error %q leaks the raw argument", err.Error())
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		t.Errorf("errors.Unwrap(err) = %v, want nil", unwrapped)
	}
}

// TestParseCLISetNoEnvExpansion pins that CLI values stay literal: the config
// file environment-expansion pass is not applied.
func TestParseCLISetNoEnvExpansion(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: `providers.openai.base_url=${BASE_URL}`, want: "${BASE_URL}"},
		{raw: `providers.openai.base_url=${MISSING:-fallback}`, want: "${MISSING:-fallback}"},
		{raw: `providers.openai.base_url=$$HOME`, want: "$$HOME"},
	}
	for _, tc := range tests {
		got, err := parseCLISet(tc.raw)
		if err != nil {
			t.Errorf("parseCLISet(%q) error = %v", tc.raw, err)
			continue
		}
		checkCLISetString(t, tc.raw, cliSetProvider(t, got.patch, "openai").BaseURL, tc.want)
	}
}

func cliSetProvider(t *testing.T, p configPatch, name string) providerPatch {
	t.Helper()
	if p.Providers == nil {
		t.Fatal("providers patch is nil")
	}
	provider, ok := (*p.Providers)[name]
	if !ok {
		t.Fatalf("provider %q missing", name)
	}
	return provider
}

func cliSetModel(t *testing.T, p configPatch) modelPatch {
	t.Helper()
	if p.Models == nil || p.Models.Definitions == nil {
		t.Fatal("models.definitions patch is nil")
	}
	model, ok := (*p.Models.Definitions)["gpt"]
	if !ok {
		t.Fatal("model \"gpt\" missing")
	}
	return model
}

func cliSetParams(t *testing.T, p configPatch) map[string]any {
	t.Helper()
	params := cliSetModel(t, p).Params
	if params == nil {
		t.Fatal("model params missing")
	}
	return *params
}

func checkCLISetString(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = <nil>, want %q", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %q, want %q", label, *got, want)
	}
}

func checkCLISetBool(t *testing.T, label string, got *bool, want bool) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = <nil>, want %v", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %v, want %v", label, *got, want)
	}
}

func checkCLISetStrings(t *testing.T, label string, got *[]string, want []string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = <nil>, want %#v", label, want)
		return
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("%s = %#v, want %#v", label, *got, want)
	}
}

func checkCLISetOne(t *testing.T, label string, got any) {
	t.Helper()
	if !reflect.DeepEqual(got, 1) {
		t.Errorf("%s = %#v, want 1", label, got)
	}
}

// TestParseCLISetRejectsCredentialFields pins that every declared credential
// field is rejected for its presence alone: assigned directly, inside an
// assigned object, through a quoted path segment, or inherited from an anchored
// mapping through a YAML alias or `<<` merge key. The reported path is the
// supplied path, never the offending leaf, and no value reaches the error.
func TestParseCLISetRejectsCredentialFields(t *testing.T) {
	const secret = "sk-live-secret-value"
	tests := []struct {
		name string
		raw  string
	}{
		{name: "provider key", raw: "providers.openai.api_key=" + secret},
		{name: "provider key empty string", raw: `providers.openai.api_key=""`},
		{name: "provider key null", raw: "providers.openai.api_key=null"},
		{name: "provider key tilde null", raw: "providers.openai.api_key=~"},
		{name: "provider key tagged null", raw: "providers.openai.api_key=!!null null"},
		{name: "provider key quoted segment", raw: `providers."openai".api_key=` + secret},
		{name: "provider key quoted segments", raw: `"providers"."openai"."api_key"="` + secret + `"`},
		{name: "provider key dotted name", raw: `providers."vendor.openai".api_key=` + secret},
		{name: "provider object", raw: "providers.openai={api_key: " + secret + "}"},
		{name: "provider object null leaf", raw: "providers.openai={api_key: null}"},
		{name: "provider object among fields", raw: `providers.openai={base_url: "https://example.com/v1", api_key: ` + secret + `}`},
		{name: "provider object quoted key", raw: `providers.openai={"api_key": ` + secret + `}`},
		{name: "providers object", raw: "providers={openai: {api_key: " + secret + "}}"},
		{name: "providers object quoted name", raw: `providers={"openai": {"api_key": ` + secret + `}}`},
		{name: "provider merge map", raw: "providers.openai={<<: {api_key: " + secret + "}}"},
		{name: "provider merge anchored map", raw: "providers.openai={<<: &b {api_key: " + secret + "}}"},
		{name: "provider merge sequence", raw: "providers.openai={<<: [{base_url: https://example.com}, {api_key: " + secret + "}]}"},
		{name: "provider merge chain", raw: "providers.openai={<<: {<<: {api_key: " + secret + "}}}"},
		{name: "provider merge alias key", raw: "providers.openai={n: &k api_key, *k: " + secret + "}"},
		{name: "providers merge alias", raw: "providers={<<: &p {openai: {api_key: " + secret + "}}}"},
		{name: "providers merge sequence alias", raw: "providers={<<: [&p {openai: {api_key: " + secret + "}}]}"},
		{name: "search kagi key", raw: "search.kagi_api_key=" + secret},
		{name: "search kagi key empty string", raw: `search.kagi_api_key=""`},
		{name: "search kagi key null", raw: "search.kagi_api_key=null"},
		{name: "search brave key", raw: "search.brave_api_key=" + secret},
		{name: "search brave key quoted segments", raw: `"search"."brave_api_key"="` + secret + `"`},
		{name: "search object", raw: `search={backend: kagi, kagi_api_key: ` + secret + `}`},
		{name: "search object merge", raw: "search={<<: &s {brave_api_key: " + secret + "}}"},
		{name: "search object merge sequence", raw: "search={<<: [{backend: brave}, {brave_api_key: " + secret + "}]}"},
		// A !!binary key is matched as the string the decoder reads, so a
		// base64 spelling of a credential field is still rejected.
		{name: "provider binary key", raw: "providers.openai={!!binary YXBpX2tleQ==: " + secret + "}"},
		{name: "provider object binary key", raw: "providers={openai: {!!binary YXBpX2tleQ==: " + secret + "}}"},
		{name: "provider binary name and key", raw: "providers={!!binary b3BlbmFp: {!!binary YXBpX2tleQ==: " + secret + "}}"},
		{name: "provider explicit binary key", raw: "providers.openai={? !!binary YXBpX2tleQ== : " + secret + "}"},
		{name: "provider merge binary key", raw: "providers.openai={<<: {!!binary YXBpX2tleQ==: " + secret + "}}"},
		{name: "search binary kagi key", raw: "search={!!binary a2FnaV9hcGlfa2V5: " + secret + "}"},
		{name: "search binary kagi key null", raw: "search={!!binary a2FnaV9hcGlfa2V5: ~}"},
		{name: "search binary brave key", raw: "search={!!binary YnJhdmVfYXBpX2tleQ==: " + secret + "}"},
		{name: "search merge binary key", raw: "search={<<: {!!binary a2FnaV9hcGlfa2V5: " + secret + "}}"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checkCLISetCredentialRejection(t, tc.raw, cliSetValueErrCredentialField, secret)
		})
	}
}

// TestParseCLISetAcceptsNonCredentialFields pins that the exclusion is limited
// to declared credential fields: api_key_env and free-form payload maps still
// accept a key named api_key, including through merges and aliases.
func TestParseCLISetAcceptsNonCredentialFields(t *testing.T) {
	const secret = "sk-live-secret-value"
	tests := []struct {
		name  string
		raw   string
		check func(t *testing.T, p configPatch)
	}{
		{
			name: "provider api_key_env",
			raw:  "providers.openai.api_key_env=OPENAI_API_KEY",
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.openai.api_key_env", cliSetProvider(t, p, "openai").APIKeyEnv, "OPENAI_API_KEY")
			},
		},
		{
			name: "provider api_key_env in object",
			raw:  `providers.openai={api_key_env: OPENAI_API_KEY}`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.openai.api_key_env", cliSetProvider(t, p, "openai").APIKeyEnv, "OPENAI_API_KEY")
			},
		},
		{
			name: "providers api_key_env",
			raw:  `providers={anthropic: {api_key_env: ANTHROPIC_API_KEY}}`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.anthropic.api_key_env", cliSetProvider(t, p, "anthropic").APIKeyEnv, "ANTHROPIC_API_KEY")
			},
		},
		{
			name: "provider headers payload",
			raw:  `providers.openai.headers={api_key: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				headers := cliSetProvider(t, p, "openai").Headers
				if headers == nil {
					t.Fatalf("providers.openai.headers is nil")
				}
				if got := (*headers)["api_key"]; got != secret {
					t.Errorf("headers[api_key] = %q, want %q", got, secret)
				}
			},
		},
		{
			name: "provider explicit merge tag non-credential key",
			raw:  `providers.openai={!!merge base_url: https://example.com}`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.openai.base_url", cliSetProvider(t, p, "openai").BaseURL, "https://example.com")
			},
		},
		{
			name: "provider explicit tag genuine merge",
			raw:  `providers.openai={!!merge <<: {base_url: https://example.com}}`,
			check: func(t *testing.T, p configPatch) {
				checkCLISetString(t, "providers.openai.base_url", cliSetProvider(t, p, "openai").BaseURL, "https://example.com")
			},
		},
		{
			name: "search explicit merge tag backend",
			raw:  `search={!!merge backend: kagi}`,
			check: func(t *testing.T, p configPatch) {
				if p.Search == nil {
					t.Fatal("search patch is nil")
				}
				checkCLISetString(t, "search.backend", p.Search.Backend, "kagi")
			},
		},
		{
			name: "provider headers explicit merge tag payload",
			raw:  `providers.openai.headers={!!merge api_key: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				headers := cliSetProvider(t, p, "openai").Headers
				if headers == nil {
					t.Fatalf("providers.openai.headers is nil")
				}
				if got := (*headers)["api_key"]; got != secret {
					t.Errorf("headers[api_key] = %q, want %q", got, secret)
				}
			},
		},
		{
			name: "model params explicit merge tag payload",
			raw:  `models.definitions.gpt.params={!!merge api_key: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				if got := cliSetParams(t, p)["api_key"]; got != secret {
					t.Errorf("params[api_key] = %#v, want %q", got, secret)
				}
			},
		},
		{
			name: "model params payload",
			raw:  `models.definitions.gpt.params={api_key: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				if got := cliSetParams(t, p)["api_key"]; got != secret {
					t.Errorf("params[api_key] = %#v, want %q", got, secret)
				}
			},
		},
		{
			name: "model extra params payload",
			raw:  `models.definitions.gpt.extra_params={api_key: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				extra := cliSetModel(t, p).ExtraParams
				if extra == nil {
					t.Fatalf("models.definitions.gpt.extra_params is nil")
				}
				if got := (*extra)["api_key"]; got != secret {
					t.Errorf("extra_params[api_key] = %#v, want %q", got, secret)
				}
			},
		},
		{
			name: "model params merge payload",
			raw:  `models.definitions.gpt.params={<<: {api_key: ` + secret + `}}`,
			check: func(t *testing.T, p configPatch) {
				if got := cliSetParams(t, p)["api_key"]; got != secret {
					t.Errorf("params[api_key] = %#v, want %q", got, secret)
				}
			},
		},
		{
			name: "model params alias payload",
			raw:  `models.definitions.gpt.params={a: &p {api_key: ` + secret + `}, b: *p}`,
			check: func(t *testing.T, p configPatch) {
				if got := cliSetParams(t, p)["b"]; !reflect.DeepEqual(got, map[string]any{"api_key": secret}) {
					t.Errorf(`params[b] = %#v, want map with api_key`, got)
				}
			},
		},
		{
			name: "provider headers binary payload",
			raw:  `providers.openai.headers={!!binary YXBpX2tleQ==: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				headers := cliSetProvider(t, p, "openai").Headers
				if headers == nil {
					t.Fatalf("providers.openai.headers is nil")
				}
				if got := (*headers)["api_key"]; got != secret {
					t.Errorf("headers[api_key] = %q, want %q", got, secret)
				}
			},
		},
		{
			name: "model params binary payload",
			raw:  `models.definitions.gpt.params={!!binary YXBpX2tleQ==: ` + secret + `}`,
			check: func(t *testing.T, p configPatch) {
				if got := cliSetParams(t, p)["api_key"]; got != secret {
					t.Errorf("params[api_key] = %#v, want %q", got, secret)
				}
			},
		},
		{
			name: "provider binary non-credential key",
			raw:  `providers.openai={!!binary dHlwZQ==: openai}`,
			check: func(t *testing.T, p configPatch) {
				prov := cliSetProvider(t, p, "openai")
				if prov.Type == nil || *prov.Type != ProviderType("openai") {
					t.Errorf("providers.openai.type = %v, want openai", prov.Type)
				}
			},
		},
		{name: "search backend", raw: "search.backend=kagi"},
		{name: "unrelated provider field", raw: "providers.anthropic.base_url=https://example.com"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCLISet(tc.raw)
			if err != nil {
				t.Fatalf("parseCLISet(%q) error = %v", tc.raw, err)
			}
			if tc.check != nil {
				tc.check(t, got.patch)
			}
		})
	}
}

// TestParseCLISetQuotedNonPrintableSegmentsStayLiteral pins that a quoted path
// segment carrying a non-printable rune survives wrapCLISetValue's marshal and
// re-decode as the same literal key: in a free-form map it is an ordinary key,
// and under `search` or a provider it stays unknown, so it cannot spell a
// declared credential field.
func TestParseCLISetQuotedNonPrintableSegmentsStayLiteral(t *testing.T) {
	runes := []struct {
		name string
		char string
	}{
		{name: "byte order mark", char: "\uFEFF"},
		{name: "line separator", char: "\u2028"},
		{name: "next line", char: "\u0085"},
		{name: "nul", char: "\x00"},
	}
	credentialTargets := []struct {
		name   string
		prefix string
		leaf   string
	}{
		{name: "search", prefix: "search", leaf: "kagi_api_key"},
		{name: "provider", prefix: "providers.openai", leaf: "api_key"},
	}
	for _, r := range runes {
		t.Run(r.name, func(t *testing.T) {
			key := r.char + "api_key"
			set, err := parseCLISet(`models.definitions.gpt.extra_params."` + key + `"=value`)
			if err != nil {
				t.Fatalf("parseCLISet() error = %v", err)
			}
			extra := cliSetModel(t, set.patch).ExtraParams
			if extra == nil {
				t.Fatal("models.definitions.gpt.extra_params is nil")
			}
			if got := (*extra)[key]; got != "value" {
				t.Errorf("extra_params[%q] = %#v, want value", key, got)
			}
			if _, ok := (*extra)["api_key"]; ok {
				t.Errorf("extra_params = %#v, must keep the non-printable key literal", *extra)
			}

			for _, target := range credentialTargets {
				_, err := parseCLISet(target.prefix + `."` + r.char + target.leaf + `"=secret`)
				var valueErr *cliSetValueError
				if !errors.As(err, &valueErr) || valueErr.category != cliSetValueErrUnknownKey {
					t.Errorf("%s: parseCLISet() error = %v, want the %q category", target.name, err, cliSetValueErrUnknownKey)
				}
				checkCLISetCredentialRejection(t, target.prefix+"."+target.leaf+"=secret", cliSetValueErrCredentialField, "secret")
			}
		})
	}
}

// TestParseCLISetQuotedMergeKeyIsLiteral pins that only the unquoted `<<` merge
// key inherits keys: a quoted "<<" stays a literal key, which strict decoding
// reports as unknown instead of as an inherited credential.
func TestParseCLISetQuotedMergeKeyIsLiteral(t *testing.T) {
	const secret = "sk-live-secret-value"
	checkCLISetCredentialRejection(t, `providers.openai={"<<": {api_key: `+secret+`}}`, cliSetValueErrUnknownKey, secret)
}

// TestParseCLISetMergeKeyPathSegmentsAreLiteral pins that a `<<` path segment
// is a literal key, not a YAML merge key. The wrapped value is re-marshalled
// before strict decoding, so a wrapper key whose style leaves it plain would
// re-parse as a merge and inherit a credential the scan never saw.
func TestParseCLISetMergeKeyPathSegmentsAreLiteral(t *testing.T) {
	const secret = "sk-live-secret-value"
	tests := []struct {
		name     string
		raw      string
		category cliSetValueErrorCategory
	}{
		{name: "search segment", raw: "search.<<={kagi_api_key: " + secret + "}", category: cliSetValueErrUnknownKey},
		{name: "provider segment", raw: "providers.q.<<={api_key: " + secret + "}", category: cliSetValueErrUnknownKey},
		{name: "providers segment", raw: "providers.<<={q: {api_key: " + secret + "}}", category: cliSetValueErrUnknownKey},
		{name: "root segment", raw: "<<={providers: {q: {api_key: " + secret + "}}}", category: cliSetValueErrUnknownKey},
		{name: "quoted search segment", raw: `search."<<"={kagi_api_key: ` + secret + `}`, category: cliSetValueErrUnknownKey},
		{name: "credential under a provider named merge key", raw: `providers."<<".api_key=` + secret, category: cliSetValueErrCredentialField},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checkCLISetCredentialRejection(t, tc.raw, tc.category, secret)
		})
	}
}

// TestParseCLISetLiteralMergeKeyAfterMarshal pins that a literal `<<` key that
// survives re-marshalling keeps its meaning: a quoted path segment into a
// free-form map stays a map key, and an explicitly tagged `<<` key inside the
// value stays the literal field name the encoder preserves with its tag.
func TestParseCLISetLiteralMergeKeyAfterMarshal(t *testing.T) {
	set, err := parseCLISet(`models.definitions.gpt.extra_params."<<"={a: 1}`)
	if err != nil {
		t.Fatalf("parseCLISet() error = %v", err)
	}
	extra := cliSetModel(t, set.patch).ExtraParams
	if extra == nil {
		t.Fatal("model extra_params missing")
	}
	want := map[string]any{"<<": map[string]any{"a": 1}}
	if !reflect.DeepEqual(*extra, want) {
		t.Errorf("model extra_params = %#v, want %#v", *extra, want)
	}

	set, err = parseCLISet(`models.definitions.gpt.params={!!str <<: 1}`)
	if err != nil {
		t.Fatalf("parseCLISet() error = %v", err)
	}
	if got := cliSetParams(t, set.patch)["<<"]; !reflect.DeepEqual(got, 1) {
		t.Errorf("model params[\"<<\"] = %#v, want 1", got)
	}
}

// TestParseCLISetExplicitMergeTagIsNotMerge pins yaml.v3 merge recognition:
// only a plain `<<` scalar inherits keys, so a key carrying an explicit !!merge
// tag is a literal field name that still matches the credential schema.
func TestParseCLISetExplicitMergeTagIsNotMerge(t *testing.T) {
	const secret = "sk-live-secret-value"
	tests := []struct {
		name string
		raw  string
	}{
		{name: "provider key", raw: "providers.openai={!!merge api_key: " + secret + "}"},
		{name: "provider key empty string", raw: `providers.openai={!!merge api_key: ""}`},
		{name: "provider key null", raw: "providers.openai={!!merge api_key: null}"},
		{name: "provider object", raw: "providers={openai: {!!merge api_key: " + secret + "}}"},
		{name: "providers object", raw: "providers={!!merge openai: {api_key: " + secret + "}}"},
		{name: "provider alias key", raw: "providers.openai={k: &m !!merge api_key, *m: " + secret + "}"},
		{name: "provider merged map", raw: "providers.openai={<<: {!!merge api_key: " + secret + "}}"},
		{name: "provider tagged merge key", raw: "providers.openai={!!merge <<: {api_key: " + secret + "}}"},
		{name: "search kagi key", raw: "search={!!merge kagi_api_key: " + secret + "}"},
		{name: "search kagi key null", raw: "search={!!merge kagi_api_key: null}"},
		{name: "search brave key", raw: "search={!!merge brave_api_key: " + secret + "}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checkCLISetCredentialRejection(t, tc.raw, cliSetValueErrCredentialField, secret)
		})
	}
}

// TestParseCLISetCredentialScanBoundsCycle pins that a merge target aliasing
// its own enclosing mapping stops at the cycle instead of recursing, so the
// sibling credential is still rejected.
func TestParseCLISetCredentialScanBoundsCycle(t *testing.T) {
	const secret = "sk-live-secret-value"
	checkCLISetCredentialRejection(t, `providers.openai=&p {<<: *p, api_key: `+secret+`}`, cliSetValueErrCredentialField, secret)
}

// TestParseCLISetCredentialScanBoundsAliasFanOut pins the node budget: each
// level merges the previous anchored mapping twice, so an unbounded walk would
// visit 2^levels mappings before returning.
func TestParseCLISetCredentialScanBoundsAliasFanOut(t *testing.T) {
	const levels = 24
	var raw strings.Builder
	raw.WriteString("providers={p0: &l0 {base_url: https://example.com}")
	for i := 1; i <= levels; i++ {
		level := strconv.Itoa(i)
		prev := strconv.Itoa(i - 1)
		raw.WriteString(", p" + level + ": &l" + level + " {<<: [*l" + prev + ", *l" + prev + "]}")
	}
	raw.WriteString(", last: *l" + strconv.Itoa(levels) + "}")
	checkCLISetCredentialRejection(t, raw.String(), cliSetValueErrValueTooComplex, "")
}

// TestParseCLISetCredentialScanBoundsDepth pins the depth bound: a pathological
// chain of nested merge keys is rejected rather than descended without limit.
func TestParseCLISetCredentialScanBoundsDepth(t *testing.T) {
	const levels = cliSetCredentialMaxDepth + 1
	raw := "providers.openai=" + strings.Repeat("{<<: ", levels) + "{base_url: https://example.com}" + strings.Repeat("}", levels)
	checkCLISetCredentialRejection(t, raw, cliSetValueErrValueTooComplex, "")
}

// TestParseCLISetCredentialScanBoundsRepeatedAlias pins that mapping pairs are
// charged to the traversal budget: one large anchored mapping reused as many
// provider values cannot cost references x pairs work.
func TestParseCLISetCredentialScanBoundsRepeatedAlias(t *testing.T) {
	const pairs = 50
	const refs = 300
	var raw strings.Builder
	raw.WriteString("providers={first: &m {")
	for i := 0; i < pairs; i++ {
		if i > 0 {
			raw.WriteString(", ")
		}
		raw.WriteString("k" + strconv.Itoa(i) + ": 0")
	}
	raw.WriteString("}")
	for i := 0; i < refs; i++ {
		raw.WriteString(", ref" + strconv.Itoa(i) + ": *m")
	}
	raw.WriteString("}")
	checkCLISetCredentialRejection(t, raw.String(), cliSetValueErrValueTooComplex, "")
}

// TestParseCLISetBinaryKeyInvalidBase64 pins that an undecodable binary key at a
// schema position is rejected as a schema mismatch, with no key text echoed.
func TestParseCLISetBinaryKeyInvalidBase64(t *testing.T) {
	const secret = "sk-live-secret-value"
	checkCLISetCredentialRejection(t, `providers.openai={!!binary not-base64!: `+secret+`}`, cliSetValueErrSchemaMismatch, secret)
}

// checkCLISetCredentialRejection asserts that raw fails as a value error with
// wantCategory and the rendered supplied path, without leaking secret or
// wrapping another error.
func checkCLISetCredentialRejection(t *testing.T, raw string, wantCategory cliSetValueErrorCategory, secret string) {
	t.Helper()
	got, err := parseCLISet(raw)
	if err == nil {
		t.Fatalf("parseCLISet(%q) = %#v; want error", raw, got)
	}
	if !reflect.DeepEqual(got, cliSetPatch{}) {
		t.Errorf("parse result on error = %#v, want zero", got)
	}
	var valueErr *cliSetValueError
	if !errors.As(err, &valueErr) {
		t.Fatalf("error type = %T, want *cliSetValueError", err)
	}
	if valueErr.category != wantCategory {
		t.Errorf("category = %q, want %q", valueErr.category, wantCategory)
	}
	segs, _, pathErr := parseCLISetPath(raw)
	if pathErr != nil {
		t.Fatalf("parseCLISetPath(%q) error = %v", raw, pathErr)
	}
	wantPath := renderCLISetPath(segs)
	if valueErr.path != wantPath {
		t.Errorf("path = %q, want supplied path %q", valueErr.path, wantPath)
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		t.Errorf("errors.Unwrap(err) = %v, want nil", unwrapped)
	}
	wantMsg := "invalid set value for " + strconv.Quote(wantPath) + ": " + string(wantCategory)
	if msg := err.Error(); msg != wantMsg {
		t.Errorf("error = %q, want %q", msg, wantMsg)
	}
	if secret != "" && strings.Contains(err.Error(), secret) {
		t.Errorf("error %q leaks the right-hand side %q", err.Error(), secret)
	}
	if strings.ContainsAny(err.Error(), "\n\x1b") {
		t.Errorf("error %q contains a raw control character", err.Error())
	}
}
