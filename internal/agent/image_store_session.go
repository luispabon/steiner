package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// imageIndexFilename is the per-session image index written under the
// session's folder.
const imageIndexFilename = "index.json"

// imageIndex is the on-disk shape of a session's index.json.
type imageIndex struct {
	Next   int        `json:"next"`
	Images []ImageRef `json:"images"`
}

// loadSessionIndex reads dir/index.json into an imageIndex. It reports whether
// an index was present; a missing folder or index is not an error.
func loadSessionIndex(dir, sessionID string) (imageIndex, bool, error) {
	var idx imageIndex
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return idx, false, nil
	}
	data, rerr := os.ReadFile(filepath.Join(dir, imageIndexFilename))
	switch {
	case rerr == nil:
		if uerr := json.Unmarshal(data, &idx); uerr != nil {
			return imageIndex{}, false, fmt.Errorf("bind session %s: read image index: %w", sessionID, uerr)
		}
		return idx, true, nil
	case os.IsNotExist(rerr):
		// No index yet: a fresh or pre-upgrade session folder.
		return idx, false, nil
	default:
		return imageIndex{}, false, fmt.Errorf("bind session %s: read image index: %w", sessionID, rerr)
	}
}

// refsFromIndex returns the unique, non-empty refs of idx keyed by ID, plus
// their registration order.
func refsFromIndex(idx imageIndex) (map[string]ImageRef, []string) {
	refs := make(map[string]ImageRef)
	order := make([]string, 0, len(idx.Images))
	for _, ref := range idx.Images {
		if ref.ID == "" {
			continue
		}
		if _, ok := refs[ref.ID]; ok {
			continue
		}
		refs[ref.ID] = ref
		order = append(order, ref.ID)
	}
	return refs, order
}

// copySessionEntry copies one non-directory entry from srcDir to dstDir,
// rewriting index file paths that point inside srcDir to sit under dstDir.
func copySessionEntry(name, srcDir, dstDir string) error {
	data, err := os.ReadFile(filepath.Join(srcDir, name))
	if err != nil {
		return fmt.Errorf("copy session images: read %s: %w", name, err)
	}
	if name == imageIndexFilename {
		data = rewriteIndexPaths(data, srcDir, dstDir)
	}
	if err := os.WriteFile(filepath.Join(dstDir, name), data, 0o644); err != nil {
		return fmt.Errorf("copy session images: write %s: %w", name, err)
	}
	return nil
}

// rewriteIndexPaths rewrites index paths under srcDir to sit under dstDir,
// leaving the original bytes when the index cannot be parsed or re-encoded.
func rewriteIndexPaths(data []byte, srcDir, dstDir string) []byte {
	var idx imageIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return data
	}
	for i := range idx.Images {
		idx.Images[i].FilePath = rewriteSessionPath(idx.Images[i].FilePath, srcDir, dstDir)
	}
	rewritten, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return data
	}
	return rewritten
}

// rewriteSessionPath rewrites a path under srcDir to sit under dstDir.
func rewriteSessionPath(path, srcDir, dstDir string) string {
	if path == "" {
		return path
	}
	if pathWithin(srcDir, path) {
		rel, err := filepath.Rel(srcDir, path)
		if err == nil {
			return filepath.Join(dstDir, rel)
		}
	}
	return path
}

// validateSessionID rejects IDs that are not a single safe path element.
func validateSessionID(sessionID string) error {
	if sessionID == "" || sessionID == "." || sessionID == ".." {
		return fmt.Errorf("bind session: invalid session id %q", sessionID)
	}
	if filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\`) {
		return fmt.Errorf("bind session: invalid session id %q", sessionID)
	}
	return nil
}

// isProcDirName reports whether dir names an ephemeral per-process folder.
func isProcDirName(dir string) bool {
	return strings.HasPrefix(filepath.Base(dir), "proc-")
}
