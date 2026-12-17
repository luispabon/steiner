package output

import (
	"fmt"
	"strings"
)

// FormatCacheBytes renders a byte count for the cache cleanup detail line.
func FormatCacheBytes(n int64) string {
	const (
		gib = 1 << 30
		mib = 1 << 20
		kib = 1 << 10
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	default:
		return fmt.Sprintf("%.1f KiB", float64(n)/kib)
	}
}

// FormatCacheCleanupDetail renders the completed cache cleanup line. Removed
// files carry their freed bytes; removed sandbox tmp directories are reported
// separately because their size is unknown. With nothing removed it names the
// host-cache skip or reports "up to date".
func FormatCacheCleanupDetail(removedFiles int, freed int64, removedTmpDirs int, pruneSkipped bool) string {
	var parts []string
	if removedFiles > 0 {
		noun := "files"
		if removedFiles == 1 {
			noun = "file"
		}
		parts = append(parts, fmt.Sprintf("%d %s, %s freed", removedFiles, noun, FormatCacheBytes(freed)))
	}
	if removedTmpDirs > 0 {
		noun := "tmp dirs"
		if removedTmpDirs == 1 {
			noun = "tmp dir"
		}
		parts = append(parts, fmt.Sprintf("%d %s removed", removedTmpDirs, noun))
	}
	if len(parts) > 0 {
		return strings.Join(parts, ", ")
	}
	if pruneSkipped {
		return "host cache bound"
	}
	return "up to date"
}
