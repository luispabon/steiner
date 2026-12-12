package licensescan

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderDeterministic(t *testing.T) {
	moduleA := Module{
		Path:     "example.com/a",
		Version:  "v0.1.0",
		Licenses: []string{"Apache-2.0", "MIT"},
		Files: []LicenseFile{
			{Path: "NOTICE", Text: "Notice body\n"},
			{Path: "LICENSE", Text: "A fence ``` inside\n"},
		},
	}
	moduleB := Module{
		Path:     "example.com/b",
		Version:  "v1.2.0",
		Licenses: []string{"MIT"},
		Files:    []LicenseFile{{Path: "LICENSE", Text: "MIT License\n"}},
	}
	report := &Report{
		GoVersion: "go1.26.11",
		GoFiles:   []LicenseFile{{Path: "LICENSE", Text: "Go license\n"}},
		Modules:   []Module{moduleB, moduleA},
	}

	first := Render(report)
	second := Render(report)
	if !bytes.Equal(first, second) {
		t.Fatal("Render is not stable across calls")
	}

	reordered := &Report{
		GoVersion: report.GoVersion,
		GoFiles:   report.GoFiles,
		Modules:   []Module{moduleA, moduleB},
	}
	if !bytes.Equal(Render(reordered), first) {
		t.Error("Render output depends on module input order")
	}

	out := string(first)
	if !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Errorf("output must end with exactly one newline, got suffix %q", out[len(out)-10:])
	}

	summary := strings.Index(out, "## Summary")
	goSection := strings.Index(out, "## Go standard library and runtime (go1.26.11)")
	aIdx := strings.Index(out, "## example.com/a v0.1.0")
	bIdx := strings.Index(out, "## example.com/b v1.2.0")
	for name, idx := range map[string]int{"Summary": summary, "Go section": goSection, "module a": aIdx, "module b": bIdx} {
		if idx < 0 {
			t.Fatalf("output is missing the %s section", name)
		}
	}
	if summary >= goSection || goSection >= aIdx || aIdx >= bIdx {
		t.Errorf("sections are out of order: summary=%d go=%d a=%d b=%d", summary, goSection, aIdx, bIdx)
	}

	apacheRow := strings.Index(out, "| Apache-2.0 | 1 |")
	mitRow := strings.Index(out, "| MIT | 2 |")
	if apacheRow < 0 || mitRow < 0 {
		t.Error("summary table is missing the expected license counts")
	}
	if apacheRow > mitRow {
		t.Error("summary rows are not sorted by license name")
	}

	if !strings.Contains(out, "````text\nA fence ``` inside\n````\n") {
		t.Error("license text with backticks is not fenced by a longer fence")
	}
	if strings.Index(out, "### LICENSE\n") > strings.Index(out, "### NOTICE\n") {
		t.Error("license files are not sorted by path")
	}
}

func TestRenderBundledComponents(t *testing.T) {
	module := Module{
		Path:     "example.com/a",
		Version:  "v0.1.0",
		Licenses: []string{"MIT"},
		Files:    []LicenseFile{{Path: "LICENSE", Text: "Module license\n"}},
	}
	bundles := []Bundle{
		{
			BundledComponent: BundledComponent{
				Name:        "Zeta tool",
				Version:     "2.0.0",
				SourceURL:   "https://example.com/zeta/tree/v2.0.0",
				LicensePath: "third_party/zeta/LICENSE.md",
			},
			Text:     "Zeta license\n",
			Licenses: []string{"Apache-2.0"},
		},
		{
			BundledComponent: BundledComponent{
				Name:        "Alpha tool",
				Version:     "1.0.0",
				SourceURL:   "https://example.com/alpha/tree/v1.0.0",
				LicensePath: "third_party/alpha/LICENSE.md",
			},
			Text:     "Alpha license\n",
			Licenses: []string{"MIT"},
		},
	}
	report := &Report{
		GoVersion: "go1.26.11",
		GoFiles:   []LicenseFile{{Path: "LICENSE", Text: "Go license\n"}},
		Modules:   []Module{module},
		Bundles:   bundles,
	}

	out := string(Render(report))

	if !strings.Contains(out, "and some of them embed the bundled components listed under") {
		t.Error("intro does not scope embedded components to some release binaries")
	}
	if strings.Contains(out, "and embed the bundled components") {
		t.Error("intro implies every release binary embeds the bundled components")
	}

	// The Go and module sections must not change when components are added. The
	// Summary table itself gains the bundled rows, so compare after it.
	withoutBundles := &Report{GoVersion: report.GoVersion, GoFiles: report.GoFiles, Modules: report.Modules}
	const goSection = "## Go standard library and runtime (go1.26.11)"
	plain := string(Render(withoutBundles))
	summary, outTail, ok := strings.Cut(out, goSection)
	if !ok {
		t.Fatalf("output is missing %q", goSection)
	}
	_, plainTail, ok := strings.Cut(plain, goSection)
	if !ok {
		t.Fatalf("output without bundled components is missing %q", goSection)
	}
	if !strings.HasPrefix(outTail, plainTail) {
		t.Error("module sections changed when bundled components were rendered")
	}

	reordered := &Report{
		GoVersion: report.GoVersion,
		GoFiles:   report.GoFiles,
		Modules:   report.Modules,
		Bundles:   []Bundle{bundles[1], bundles[0]},
	}
	if second := Render(reordered); !bytes.Equal(second, []byte(out)) {
		t.Error("Render output depends on bundle input order")
	}
	if !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Errorf("output must end with exactly one newline, got suffix %q", out[len(out)-10:])
	}

	bundledSection := strings.Index(out, "## Bundled components")
	if bundledSection < 0 {
		t.Fatal("output is missing the bundled components section")
	}
	if bundledSection < strings.Index(out, "## example.com/a v0.1.0") {
		t.Error("bundled components section is not after the module sections")
	}

	for _, row := range []string{"| Bundled component | Version | License |", "| Alpha tool | 1.0.0 | MIT |", "| Zeta tool | 2.0.0 | Apache-2.0 |"} {
		if !strings.Contains(summary, row) {
			t.Errorf("summary is missing row %q", row)
		}
	}
	if strings.Index(summary, "| Alpha tool |") > strings.Index(summary, "| Zeta tool |") {
		t.Error("summary rows are not sorted by component name")
	}

	section := out[bundledSection:]
	if !strings.Contains(section, "Some Steiner release binaries embed the non-Go components below.") {
		t.Error("bundled section does not scope components to some release binaries")
	}
	for _, want := range []string{
		"### Alpha tool 1.0.0\n\nSource: https://example.com/alpha/tree/v1.0.0\n\nLicenses detected: MIT\n\n#### third_party/alpha/LICENSE.md\n\n```text\nAlpha license\n```\n",
		"### Zeta tool 2.0.0\n\nSource: https://example.com/zeta/tree/v2.0.0\n\nLicenses detected: Apache-2.0\n\n#### third_party/zeta/LICENSE.md\n\n```text\nZeta license\n```\n",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("bundled section is missing %q", want)
		}
	}
	if strings.Index(section, "### Alpha tool") > strings.Index(section, "### Zeta tool") {
		t.Error("bundled subsections are not sorted by component name")
	}
}
