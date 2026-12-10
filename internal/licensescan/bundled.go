package licensescan

import (
	"fmt"
	"os"
	"path/filepath"
)

// BundledComponent is a non-Go third-party component embedded in a Steiner
// release binary.
type BundledComponent struct {
	// Name identifies the component in the notices heading.
	Name string
	// Version is the upstream release the embedded files come from.
	Version string
	// SourceURL links the upstream source of that release.
	SourceURL string
	// LicensePath is the component license file, slash-separated and relative
	// to the scan root.
	LicensePath string
}

// BundledComponents lists the non-Go components embedded in release binaries.
// The vendored license files live in the repository so the notices build does
// not need network access.
var BundledComponents = []BundledComponent{
	{
		Name:        "Microsoft eXecution Container launcher (wxc-exec.exe)",
		Version:     "1.2.0",
		SourceURL:   "https://github.com/microsoft/mxc/tree/v1.2.0",
		LicensePath: "third_party/mxc/LICENSE.md",
	},
}

// Bundle is a bundled component with the license text reproduced for it.
type Bundle struct {
	BundledComponent
	// Text is the license file contents with CRLF endings normalised to LF.
	Text string
	// Licenses are the detected license names for Text.
	Licenses []string
}

// collectBundles reads the license file of every component under root. A
// missing or unreadable file is an error: the notices must reproduce the text
// rather than drop the component.
func collectBundles(root string, components []BundledComponent) ([]Bundle, error) {
	bundles := make([]Bundle, 0, len(components))
	for _, component := range components {
		text, err := readBundledLicense(root, component.LicensePath)
		if err != nil {
			return nil, fmt.Errorf("bundled component %s: %w", component.Name, err)
		}
		file := LicenseFile{Path: component.LicensePath, Text: text}
		bundles = append(bundles, Bundle{
			BundledComponent: component,
			Text:             text,
			Licenses:         detectLicenses([]LicenseFile{file}),
		})
	}
	return bundles, nil
}

// readBundledLicense reads the component license at path relative to root. A
// path that is empty, absolute or lexically escapes root is rejected, including
// escapes hidden behind interior parent references. Paths are not resolved
// against symlinks: BundledComponents paths are developer-maintained constants.
func readBundledLicense(root, path string) (string, error) {
	slashPath := filepath.ToSlash(path)
	if !filepath.IsLocal(path) {
		return "", fmt.Errorf("license path %q must be relative to the scan root", path)
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(slashPath)))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", slashPath, err)
	}
	return normaliseText(string(data)), nil
}
