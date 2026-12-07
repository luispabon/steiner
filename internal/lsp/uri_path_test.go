package lsp

import (
	"context"
	"runtime"
	"testing"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

// driveCaseURI exercises the drive-letter casing that uri.URI.FsPath lowers.
func driveCaseURI() uri.URI {
	return uri.MustParse("file:///c:/work/a.go")
}

// driveCaseWant returns the normalized path for driveCaseURI on the host.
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
