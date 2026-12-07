package lsp

import (
	"context"
	"runtime"
	"testing"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func TestNormalizeURIPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		path    string
		windows bool
		want    string
	}{
		{name: "windows lower drive letter", path: `c:\work\a.go`, windows: true, want: `C:\work\a.go`},
		{name: "windows upper drive letter", path: `C:\work\a.go`, windows: true, want: `C:\work\a.go`},
		{name: "windows bare drive", path: "c:", windows: true, want: "C:"},
		{name: "windows UNC", path: `\\server\share\a.go`, windows: true, want: `\\server\share\a.go`},
		{name: "windows extended UNC", path: `\\?\c:\work\a.go`, windows: true, want: `\\?\c:\work\a.go`},
		{name: "windows non-alpha prefix", path: `1:\work\a.go`, windows: true, want: `1:\work\a.go`},
		{name: "windows relative", path: `work\a.go`, windows: true, want: `work\a.go`},
		{name: "windows empty", path: "", windows: true, want: ""},
		{name: "unix drive-like path", path: `c:\work\a.go`, windows: false, want: `c:\work\a.go`},
		{name: "unix slash drive", path: "c:/work/a.go", windows: false, want: "c:/work/a.go"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := normalizeURIPath(tt.path, tt.windows); got != tt.want {
				t.Errorf("normalizeURIPath(%q, %v) = %q, want %q", tt.path, tt.windows, got, tt.want)
			}
		})
	}
}

func TestURIToPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		rawURI  string
		posix   string
		windows string
	}{
		{name: "lower drive letter", rawURI: "file:///c:/work/a.go", posix: "c:/work/a.go", windows: `C:\work\a.go`},
		{name: "upper drive letter", rawURI: "file:///C:/work/a.go", posix: "c:/work/a.go", windows: `C:\work\a.go`},
		{name: "unix absolute", rawURI: "file:///home/user/a.go", posix: "/home/user/a.go", windows: `\home\user\a.go`},
		{name: "UNC", rawURI: "file://server/share/a.go", posix: "//server/share/a.go", windows: `\\server\share\a.go`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u := uri.MustParse(tt.rawURI)
			want := tt.posix
			if runtime.GOOS == "windows" {
				want = tt.windows
			}
			if got := uriToPath(u); got != want {
				t.Errorf("uriToPath(%q) = %q, want %q", tt.rawURI, got, want)
			}
		})
	}
}

// driveCaseURI exercises the mismatch uriToPath fixes: uri.FsPath lower-cases
// the drive letter, filepath does not.
func driveCaseURI() uri.URI {
	return uri.MustParse("file:///c:/work/a.go")
}

// driveCaseWant returns the expected path for driveCaseURI on the host platform.
func driveCaseWant() string {
	if runtime.GOOS == "windows" {
		return `C:\work\a.go`
	}
	return "c:/work/a.go"
}

func TestPublishDiagnosticsNormalizesDriveLetter(t *testing.T) {
	t.Parallel()
	ch := &clientHandler{diagnostics: make(chan PublishedDiagnostics, 1)}
	params := &protocol.PublishDiagnosticsParams{
		URI: driveCaseURI(),
		Diagnostics: []protocol.Diagnostic{
			{Message: protocol.String("boom")},
		},
	}
	if err := ch.PublishDiagnostics(context.Background(), params); err != nil {
		t.Fatalf("PublishDiagnostics: %v", err)
	}

	pub := <-ch.diagnostics
	want := driveCaseWant()
	if pub.File != want {
		t.Errorf("published file = %q, want %q", pub.File, want)
	}
	if len(pub.Items) != 1 || pub.Items[0].File != want {
		t.Errorf("published items = %+v, want one item for %q", pub.Items, want)
	}
}

func TestWorkspaceSymbolLocationUriOnlyNormalizesDriveLetter(t *testing.T) {
	t.Parallel()
	got := workspaceSymbolToSymbolInfo(protocol.WorkspaceSymbol{
		BaseSymbolInformation: protocol.BaseSymbolInformation{Name: "X"},
		Location:              &protocol.LocationUriOnly{URI: driveCaseURI()},
	})

	want := driveCaseWant()
	if got.File != want {
		t.Errorf("LocationUriOnly file = %q, want %q", got.File, want)
	}
	if got.Line != 1 || got.Column != 1 {
		t.Errorf("LocationUriOnly position = (%d, %d), want (1, 1)", got.Line, got.Column)
	}
}

func TestToLocationNormalizesDriveLetter(t *testing.T) {
	t.Parallel()
	got := toLocation(driveCaseURI(), protocol.Range{})

	want := driveCaseWant()
	if got.File != want {
		t.Errorf("toLocation file = %q, want %q", got.File, want)
	}
}
