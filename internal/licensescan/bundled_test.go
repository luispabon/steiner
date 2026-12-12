package licensescan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCollectBundles(t *testing.T) {
	write := func(t *testing.T, root, path, text string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("create fixture directory: %v", err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}

	t.Run("reads vendored license", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "third_party/mxc/LICENSE.md", "MIT License\r\nCopyright (c) Microsoft Corporation.\n")

		bundles, err := collectBundles(root, BundledComponents)
		if err != nil {
			t.Fatalf("collectBundles: %v", err)
		}
		if len(bundles) != 1 {
			t.Fatalf("got %d bundles, want 1", len(bundles))
		}
		got := bundles[0]
		want := BundledComponents[0]
		if got.BundledComponent != want {
			t.Errorf("component = %+v, want %+v", got.BundledComponent, want)
		}
		if got.Text != "MIT License\nCopyright (c) Microsoft Corporation.\n" {
			t.Errorf("text = %q, want CRLF normalised to LF", got.Text)
		}
		if !reflect.DeepEqual(got.Licenses, []string{"MIT"}) {
			t.Errorf("licenses = %v, want [MIT]", got.Licenses)
		}
	})

	t.Run("missing license file", func(t *testing.T) {
		_, err := collectBundles(t.TempDir(), BundledComponents)
		if err == nil {
			t.Fatal("collectBundles without the vendored license returned no error")
		}
		for _, want := range []string{BundledComponents[0].Name, BundledComponents[0].LicensePath} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want substring %q", err, want)
			}
		}
	})

	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{name: "empty path", path: "", wantErr: "must be relative to the scan root"},
		{name: "absolute path", path: "/etc/LICENSE", wantErr: "must be relative to the scan root"},
		{name: "escaping path", path: "../LICENSE", wantErr: "must be relative to the scan root"},
		{name: "nested escaping path", path: "third_party/../../../LICENSE", wantErr: "must be relative to the scan root"},
		{name: "escaping path after subdirectory", path: "third_party/../../LICENSE", wantErr: "must be relative to the scan root"},
		{name: "absent file", path: "third_party/absent/LICENSE.md", wantErr: "read third_party/absent/LICENSE.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readBundledLicense(t.TempDir(), tt.path)
			if err == nil {
				t.Fatalf("readBundledLicense(%q) returned no error, want one containing %q", tt.path, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want substring %q", err, tt.wantErr)
			}
		})
	}
}
