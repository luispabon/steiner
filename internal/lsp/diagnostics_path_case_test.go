package lsp

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func TestNormalizeDriveCase(t *testing.T) {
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
			if got := normalizeDriveCase(tt.path, tt.windows); got != tt.want {
				t.Errorf("normalizeDriveCase(%q, %v) = %q, want %q", tt.path, tt.windows, got, tt.want)
			}
		})
	}
}

// TestURIFilePathsPreserveFsPath pins that protocol URIs convert to plain
// FsPath values: drive-case matching happens only where diagnostics compare a
// published file with the requested file.
func TestURIFilePathsPreserveFsPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		rawURI string
	}{
		{name: "lower drive letter", rawURI: "file:///c:/work/a.go"},
		{name: "upper drive letter", rawURI: "file:///C:/work/a.go"},
		{name: "unix absolute", rawURI: "file:///home/user/a.go"},
		{name: "UNC", rawURI: "file://server/share/a.go"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u := uri.MustParse(tt.rawURI)
			want := u.FsPath()

			ch := &clientHandler{diagnostics: make(chan PublishedDiagnostics, 1)}
			if err := ch.PublishDiagnostics(context.Background(), &protocol.PublishDiagnosticsParams{
				URI:         u,
				Diagnostics: []protocol.Diagnostic{{Message: protocol.String("boom")}},
			}); err != nil {
				t.Fatalf("PublishDiagnostics: %v", err)
			}
			pub := <-ch.diagnostics
			if pub.File != want {
				t.Errorf("published file = %q, want %q", pub.File, want)
			}
			if len(pub.Items) != 1 || pub.Items[0].File != want {
				t.Errorf("published items = %+v, want one item for %q", pub.Items, want)
			}

			if got := toLocation(u, protocol.Range{}).File; got != want {
				t.Errorf("toLocation file = %q, want %q", got, want)
			}

			sym := workspaceSymbolToSymbolInfo(protocol.WorkspaceSymbol{
				BaseSymbolInformation: protocol.BaseSymbolInformation{Name: "X"},
				Location:              &protocol.LocationUriOnly{URI: u},
			})
			if sym.File != want {
				t.Errorf("LocationUriOnly file = %q, want %q", sym.File, want)
			}
		})
	}
}

// setDriveCase rewrites only the drive letter of an absolute Windows path.
func setDriveCase(path, casing string) string {
	if len(path) < 2 || path[1] != ':' {
		return path
	}
	c := path[0]
	switch casing {
	case "lower":
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
	case "upper":
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
	}
	return string(c) + path[1:]
}

// rawFileURI builds an uncanonicalized file URI so tests can publish either
// drive-letter casing.
func rawFileURI(path string) uri.URI {
	return uri.URI("file:///" + filepath.ToSlash(path))
}

func TestDiagnosticsMatchesDriveLetterCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive letters are required")
	}
	t.Parallel()

	for _, requestCase := range []string{"upper", "lower"} {
		for _, publishCase := range []string{"upper", "lower"} {
			t.Run("request_"+requestCase+"/published_"+publishCase, func(t *testing.T) {
				t.Parallel()
				fs := newFakeServer()
				ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
				defer cancel()

				tmpdir := t.TempDir()
				file := filepath.Join(tmpdir, "main.go")
				writeTestGoFile(t, file)

				m := NewManager(mutateDiagnosticsTestConfig(), tmpdir, nil, ManagerOptions{WarnFn: func(string) {}})
				defer func() { _ = m.Close() }()
				installReadyFakeSession(ctx, t, m, fs, tmpdir)

				pubURI := rawFileURI(setDriveCase(file, publishCase))
				fs.onDidOpen = func(ctx context.Context, _ *protocol.DidOpenTextDocumentParams) {
					fs.notifyDiagnostics(context.WithoutCancel(ctx), t, &protocol.PublishDiagnosticsParams{
						URI: pubURI,
						Diagnostics: []protocol.Diagnostic{{
							Severity: protocol.DiagnosticSeverityError,
							Message:  protocol.String("boom"),
						}},
					})
				}

				got, err := m.Diagnostics(ctx, setDriveCase(file, requestCase))
				if err != nil {
					t.Fatalf("Diagnostics: %v", err)
				}
				if got.WindowExpired {
					t.Fatal("WindowExpired = true, want false: publication did not match the requested file")
				}
				if len(got.Items) != 1 || got.Items[0].Message != "boom" {
					t.Fatalf("items = %+v, want one boom diagnostic", got.Items)
				}
				if got.Items[0].File != pubURI.FsPath() {
					t.Errorf("item file = %q, want %q", got.Items[0].File, pubURI.FsPath())
				}
			})
		}
	}
}

func TestPostMutateDiagnosticsMatchesDriveLetterCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive letters are required")
	}
	t.Parallel()

	for _, requestCase := range []string{"upper", "lower"} {
		for _, publishCase := range []string{"upper", "lower"} {
			t.Run("request_"+requestCase+"/published_"+publishCase, func(t *testing.T) {
				t.Parallel()
				fs := newFakeServer()
				ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
				defer cancel()

				tmpdir := t.TempDir()
				file := filepath.Join(tmpdir, "main.go")
				writeTestGoFile(t, file)

				m := NewManager(mutateDiagnosticsTestConfig(), tmpdir, nil, ManagerOptions{WarnFn: func(string) {}})
				defer func() { _ = m.Close() }()
				installReadyFakeSession(ctx, t, m, fs, tmpdir)

				pubURI := rawFileURI(setDriveCase(file, publishCase))
				fs.onDidOpen = func(ctx context.Context, _ *protocol.DidOpenTextDocumentParams) {
					fs.notifyDiagnostics(context.WithoutCancel(ctx), t, &protocol.PublishDiagnosticsParams{
						URI: pubURI,
						Diagnostics: []protocol.Diagnostic{{
							Severity: protocol.DiagnosticSeverityError,
							Message:  protocol.String("boom"),
						}},
					})
				}

				got := PostMutateDiagnostics(ctx, m, []string{setDriveCase(file, requestCase)})
				want := "Diagnostics after mutation:\nmain.go:1:1 error: boom"
				if got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			})
		}
	}
}
