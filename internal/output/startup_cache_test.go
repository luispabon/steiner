package output

import "testing"

func TestFormatCacheCleanupDetail(t *testing.T) {
	tests := []struct {
		name           string
		removedFiles   int
		freed          int64
		removedTmpDirs int
		pruneSkipped   bool
		want           string
	}{
		{name: "files", removedFiles: 2, freed: 3 << 20, want: "2 files, 3.0 MiB freed"},
		{name: "singular file", removedFiles: 1, freed: 2048, want: "1 file, 2.0 KiB freed"},
		{name: "files and tmp dirs", removedFiles: 2, freed: 3 << 20, removedTmpDirs: 2, want: "2 files, 3.0 MiB freed, 2 tmp dirs removed"},
		{name: "singular tmp dir", removedTmpDirs: 1, want: "1 tmp dir removed"},
		{name: "up to date", want: "up to date"},
		{name: "host cache bound", pruneSkipped: true, want: "host cache bound"},
		{name: "host cache bound with tmp dir removed", removedTmpDirs: 1, pruneSkipped: true, want: "1 tmp dir removed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatCacheCleanupDetail(tc.removedFiles, tc.freed, tc.removedTmpDirs, tc.pruneSkipped); got != tc.want {
				t.Errorf("FormatCacheCleanupDetail(%d, %d, %d, %t) = %q, want %q", tc.removedFiles, tc.freed, tc.removedTmpDirs, tc.pruneSkipped, got, tc.want)
			}
		})
	}
}

func TestFormatCacheBytes(t *testing.T) {
	tests := []struct {
		name string
		in   int64
		want string
	}{
		{name: "zero", in: 0, want: "0.0 KiB"},
		{name: "under one kib", in: 400, want: "0.4 KiB"},
		{name: "kib", in: 2048, want: "2.0 KiB"},
		{name: "just under one mib", in: (1 << 20) - 1024, want: "1023.0 KiB"},
		{name: "mib", in: 3 << 20, want: "3.0 MiB"},
		{name: "just under one gib", in: (1 << 30) - 1024*1024, want: "1023.0 MiB"},
		{name: "gib", in: 1 << 30, want: "1.0 GiB"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatCacheBytes(tc.in); got != tc.want {
				t.Errorf("FormatCacheBytes(%d) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
