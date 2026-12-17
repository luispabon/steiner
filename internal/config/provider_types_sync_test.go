package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type providerTypeConstant struct {
	name  string
	value ProviderType
}

// declaredProviderTypeConstants parses the config package source and returns
// every ProviderType constant, so a new constant cannot be added without an
// allProviderTypes entry.
func declaredProviderTypeConstants(t *testing.T) []providerTypeConstant {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve sync test source path")
	}

	var constants []providerTypeConstant
	for _, file := range parsePackageSourceFiles(t, filepath.Dir(thisFile)) {
		for _, decl := range file.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.CONST {
				continue
			}
			for _, spec := range genDecl.Specs {
				valueSpec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				ident, ok := valueSpec.Type.(*ast.Ident)
				if !ok || ident.Name != "ProviderType" {
					continue
				}
				if len(valueSpec.Values) != 1 || len(valueSpec.Names) != 1 {
					t.Fatalf("%s: ProviderType constants must declare one name and one string literal", valueSpec.Names[0].Name)
				}
				constants = append(constants, providerTypeConstant{
					name:  valueSpec.Names[0].Name,
					value: ProviderType(unquoteProviderTypeLiteral(t, valueSpec.Values[0])),
				})
			}
		}
	}
	if len(constants) == 0 {
		t.Fatal("no ProviderType constants found in config source")
	}
	sort.Slice(constants, func(i, j int) bool { return constants[i].name < constants[j].name })
	return constants
}

// parsePackageSourceFiles parses the non-test Go files in dir so sync tests
// read the same declarations the compiler sees, independent of working
// directory changes made by other tests.
func parsePackageSourceFiles(t *testing.T, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package source directory %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatalf("no Go source files found in %s", dir)
	}
	return files
}

func unquoteProviderTypeLiteral(t *testing.T, expr ast.Expr) string {
	t.Helper()
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		t.Fatalf("ProviderType constant value is not a string literal: %T", expr)
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		t.Fatalf("unquote ProviderType constant %s: %v", lit.Value, err)
	}
	return value
}

func TestAllProviderTypesMatchDeclaredConstants(t *testing.T) {
	declared := declaredProviderTypeConstants(t)

	declaredSet := make(map[ProviderType]string, len(declared))
	for _, constant := range declared {
		if previous, dup := declaredSet[constant.value]; dup {
			t.Errorf("ProviderType constants %s and %s share value %q", previous, constant.name, constant.value)
			continue
		}
		declaredSet[constant.value] = constant.name
	}

	listed := make(map[ProviderType]bool, len(allProviderTypes))
	for i, providerType := range allProviderTypes {
		if listed[providerType] {
			t.Errorf("allProviderTypes[%d] repeats %q", i, providerType)
			continue
		}
		listed[providerType] = true
		if _, ok := declaredSet[providerType]; !ok {
			t.Errorf("allProviderTypes[%d] = %q is not a declared ProviderType constant", i, providerType)
		}
	}
	for value, name := range declaredSet {
		if !listed[value] {
			t.Errorf("ProviderType constant %s (%q) is missing from allProviderTypes", name, value)
		}
	}
}

func TestProviderTypeValidMatchesDeclaredConstants(t *testing.T) {
	for _, constant := range declaredProviderTypeConstants(t) {
		if !constant.value.Valid() {
			t.Errorf("ProviderType(%q).Valid() = false for constant %s, want true", constant.value, constant.name)
		}
	}
	for _, unknown := range []ProviderType{"", "not_a_provider"} {
		if unknown.Valid() {
			t.Errorf("ProviderType(%q).Valid() = true, want false", unknown)
		}
	}
}
