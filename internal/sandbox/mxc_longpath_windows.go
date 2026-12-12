//go:build windows

package sandbox

import (
	"fmt"
	"strings"
)

// mxcExpandLongPath rewrites the 8.3 short names in path's existing prefix to
// the long names the file system records, leaving a missing tail literal. A
// short-spelled protected path and the long spelling its policy comparison
// carries then name one object. Windows generates a short name only with "~N"
// in it, so a path without one is returned unchanged. A path that is genuinely
// absent keeps its spelling; every other lookup failure is an error, so an
// unexpanded alias is never taken for a separate object.
func mxcExpandLongPath(path string) (string, error) {
	if !strings.Contains(path, "~") {
		return path, nil
	}
	cleaned := cleanWindowsPath(path)
	root, ok := windowsVolumeRoot(cleaned)
	if !ok {
		return "", fmt.Errorf("path %q is not an absolute drive or UNC path", path)
	}
	components := mxcTailComponents(cleaned, root)
	for i := len(components); i >= 0; i-- {
		prefix := mxcJoinFinalPath(root, strings.Join(components[:i], `\`))
		long, err := mxcLongPathSpelling(prefix)
		if err != nil {
			if mxcMissingPath(err) {
				continue
			}
			return "", fmt.Errorf("long path of %q: %w", prefix, err)
		}
		return mxcJoinFinalPath(long, strings.Join(components[i:], `\`)), nil
	}
	return "", fmt.Errorf("long path of %q: no existing component", path)
}
