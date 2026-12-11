package sandbox

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// validateCanonicalGrants is the single grant validator used at startup and on
// every MXC wrap. It resolves every grant path, the grant metadata, the
// protected launch directory and the scoped protected paths to their final
// paths with the injected resolver, de-duplicates them on the boundary-aware
// Windows key, and enforces D16: no write grant may equal or contain the
// protected directory, and the writable and read-only lists may nest only
// where mxcGrants records the purpose that allows it. Any resolution failure
// is an error, never a pass. resolve is injected because only the Windows
// resolver touches the filesystem.
func validateCanonicalGrants(g mxcGrants, protectedDir string, scoped bool, scopeProtected []string, resolve func(string) (string, error)) (mxcGrants, error) {
	if resolve == nil {
		return mxcGrants{}, errors.New("mxc grants: no final-path resolver")
	}
	if protectedDir == "" {
		return mxcGrants{}, errors.New("mxc grants: protected directory is empty")
	}
	canonical, err := canonicalizeMXCGrants(g, resolve)
	if err != nil {
		return mxcGrants{}, err
	}
	protected, err := resolveMXCFinalPath("protected directory", protectedDir, resolve)
	if err != nil {
		return mxcGrants{}, err
	}
	scope, err := resolveMXCFinalPaths("scope protected", scopeProtected, resolve)
	if err != nil {
		return mxcGrants{}, err
	}
	if err := checkMXCGrantConflicts(canonical, protected, scoped, scope); err != nil {
		return mxcGrants{}, err
	}
	return canonical, nil
}

// canonicalizeMXCGrants resolves and de-duplicates every grant list and the
// provenance metadata, so later checks compare final paths only.
func canonicalizeMXCGrants(g mxcGrants, resolve func(string) (string, error)) (mxcGrants, error) {
	lists := []struct {
		label string
		src   []string
		dst   *[]string
	}{
		{"readwrite", g.RW, &g.RW},
		{"readonly", g.RO, &g.RO},
		{"named readwrite", g.NamedRWInRO, &g.NamedRWInRO},
		{"named readonly", g.NamedROInRW, &g.NamedROInRW},
		{"rw host mount", g.RWHostMounts, &g.RWHostMounts},
		{"ro host mount", g.ROHostMounts, &g.ROHostMounts},
		{"volume root", g.VolumeRoots, &g.VolumeRoots},
	}
	for _, list := range lists {
		canonical, err := resolveMXCFinalPaths(list.label, list.src, resolve)
		if err != nil {
			return mxcGrants{}, err
		}
		*list.dst = canonical
	}
	fields := []struct {
		label string
		src   string
		dst   *string
	}{
		{"readonly project root", g.ROProject, &g.ROProject},
		{"readonly worktree", g.ROWorktree, &g.ROWorktree},
		{"git root", g.GitRoot, &g.GitRoot},
	}
	for _, field := range fields {
		if field.src == "" {
			*field.dst = ""
			continue
		}
		canonical, err := resolveMXCFinalPath(field.label, field.src, resolve)
		if err != nil {
			return mxcGrants{}, err
		}
		*field.dst = canonical
	}
	return g, nil
}

// resolveMXCFinalPath resolves one path and wraps any failure with the grant
// role, so a startup error names the offending setting path.
func resolveMXCFinalPath(label, path string, resolve func(string) (string, error)) (string, error) {
	final, err := resolve(path)
	if err != nil {
		return "", fmt.Errorf("mxc grants %s: resolve %q: %w", label, path, err)
	}
	if final == "" {
		return "", fmt.Errorf("mxc grants %s: resolve %q: resolver returned an empty path", label, path)
	}
	return final, nil
}

// resolveMXCFinalPaths resolves, de-duplicates on the final-path key and sorts
// one list so every later check and the returned grants are deterministic.
func resolveMXCFinalPaths(label string, paths []string, resolve func(string) (string, error)) ([]string, error) {
	var out []string
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		final, err := resolveMXCFinalPath(label, path, resolve)
		if err != nil {
			return nil, err
		}
		key := windowsPathKey(final)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, final)
	}
	sort.Slice(out, func(i, j int) bool { return windowsPathKey(out[i]) < windowsPathKey(out[j]) })
	return out, nil
}

// mxcGrantKeyIndex is the final-path view of the canonical grants: path keys
// plus the role sets every nesting rule needs.
type mxcGrantKeyIndex struct {
	ro                       map[string]string
	namedRWInRO, namedROInRW map[string]struct{}
	rwHostMounts             map[string]struct{}
	roHostMounts             map[string]struct{}
	volumeRoots              map[string]struct{}
	roProject, roWorktree    string
	gitRoot                  string
}

func newMXCGrantKeyIndex(g mxcGrants) mxcGrantKeyIndex {
	index := mxcGrantKeyIndex{
		ro:           make(map[string]string, len(g.RO)),
		namedRWInRO:  make(map[string]struct{}, len(g.NamedRWInRO)),
		namedROInRW:  make(map[string]struct{}, len(g.NamedROInRW)),
		rwHostMounts: make(map[string]struct{}, len(g.RWHostMounts)),
		roHostMounts: make(map[string]struct{}, len(g.ROHostMounts)),
		volumeRoots:  make(map[string]struct{}, len(g.VolumeRoots)),
	}
	for _, path := range g.RO {
		index.ro[windowsPathKey(path)] = path
	}
	for _, path := range g.NamedRWInRO {
		index.namedRWInRO[windowsPathKey(path)] = struct{}{}
	}
	for _, path := range g.NamedROInRW {
		index.namedROInRW[windowsPathKey(path)] = struct{}{}
	}
	for _, path := range g.RWHostMounts {
		index.rwHostMounts[windowsPathKey(path)] = struct{}{}
	}
	for _, path := range g.ROHostMounts {
		index.roHostMounts[windowsPathKey(path)] = struct{}{}
	}
	for _, path := range g.VolumeRoots {
		// A mapped or subst drive root can resolve to an ordinary directory, so
		// the D16 exemption belongs to a resolved volume root only.
		if !mxcIsVolumeRootPath(path) {
			continue
		}
		index.volumeRoots[windowsPathKey(path)] = struct{}{}
	}
	index.roProject = windowsPathKey(g.ROProject)
	index.roWorktree = windowsPathKey(g.ROWorktree)
	index.gitRoot = windowsPathKey(g.GitRoot)
	return index
}

// mxcIsVolumeRootPath reports whether a canonical grant path is still a volume
// root: a drive root or UNC share root, with or without an extended-length
// prefix, and nothing below it.
func mxcIsVolumeRootPath(path string) bool {
	root, ok := windowsVolumeRoot(path)
	return ok && windowsPathKey(root) == windowsPathKey(path)
}

// checkMXCGrantConflicts applies every D16 rule to the canonical grants.
func checkMXCGrantConflicts(g mxcGrants, protected string, scoped bool, scopeProtected []string) error {
	index := newMXCGrantKeyIndex(g)
	if err := checkMXCDistinctGrants(g, index); err != nil {
		return err
	}
	if err := checkMXCProtectedGrants(g, index, windowsPathKey(protected)); err != nil {
		return err
	}
	if err := checkMXCNestedGrants(g, index, scoped); err != nil {
		return err
	}
	if scoped {
		return checkMXCScopedHostMounts(g, scopeProtected)
	}
	return nil
}

// checkMXCDistinctGrants rejects one final path granted both writable and
// read-only: MXC would apply one of the two. A volume root granted read-write
// is the D7 conflict and fails here through its read-only volume-root grant.
func checkMXCDistinctGrants(g mxcGrants, index mxcGrantKeyIndex) error {
	for _, rwPath := range g.RW {
		key := windowsPathKey(rwPath)
		roPath, ok := index.ro[key]
		if !ok {
			continue
		}
		return fmt.Errorf("mxc grants: %q is both readwrite and readonly (also %q)%s", rwPath, roPath, mxcHostMountSettingHint(index, key))
	}
	return nil
}

// checkMXCProtectedGrants rejects any write grant that equals or contains the
// protected launch directory, or that the protected directory contains. Both
// directions matter: a write grant above it exposes the directory, and one
// inside it is written by the sandbox under a directory the launcher uses.
func checkMXCProtectedGrants(g mxcGrants, index mxcGrantKeyIndex, protectedKey string) error {
	for _, rwPath := range g.RW {
		key := windowsPathKey(rwPath)
		if windowsKeyWithin(protectedKey, key) {
			return fmt.Errorf("mxc grants: readwrite path %q equals or contains the protected directory%s", rwPath, mxcHostMountSettingHint(index, key))
		}
		if windowsKeyWithin(key, protectedKey) {
			return fmt.Errorf("mxc grants: protected directory contains readwrite path %q%s", rwPath, mxcHostMountSettingHint(index, key))
		}
	}
	return nil
}

// checkMXCNestedGrants enforces the D16 nesting rules in both list directions:
// an RW path inside a Git root or an RO host mount is always an error, an RW
// path inside the read-only project or worktree must be a named plan, git
// metadata, tool-state or (unscoped) host-mount grant, and an RO path inside
// an RW path must be a named entry such as the scope's .git pointer.
func checkMXCNestedGrants(g mxcGrants, index mxcGrantKeyIndex, scoped bool) error {
	if err := checkMXCForbiddenParents(g, index); err != nil {
		return err
	}
	if err := checkMXCRWInsideRO(g, index, scoped); err != nil {
		return err
	}
	return checkMXCROInsideRW(g, index)
}

// checkMXCForbiddenParents rejects an RW path under the Git root or under a
// user-configured RO host mount. Neither provenance exempts a path: those
// parents always bar writable nesting.
func checkMXCForbiddenParents(g mxcGrants, index mxcGrantKeyIndex) error {
	for _, rwPath := range g.RW {
		key := windowsPathKey(rwPath)
		if index.gitRoot != "" && windowsKeyUnder(key, index.gitRoot) {
			return fmt.Errorf("mxc grants: readwrite path %q is inside the Git root %q", rwPath, g.GitRoot)
		}
		for _, mount := range g.ROHostMounts {
			if windowsKeyUnder(key, windowsPathKey(mount)) {
				return fmt.Errorf("mxc grants: readwrite path %q is inside readonly host mount %q (sandbox.host_mounts)", rwPath, mount)
			}
		}
	}
	return nil
}

// checkMXCRWInsideRO allows an RW path under an RO path only when the grant is
// named and the RO parent is the read-only project root or worktree. In scoped
// sessions a host mount inside the read-only worktree stays an error.
func checkMXCRWInsideRO(g mxcGrants, index mxcGrantKeyIndex, scoped bool) error {
	for _, roPath := range g.RO {
		roKey := windowsPathKey(roPath)
		if _, ok := index.volumeRoots[roKey]; ok {
			// A resolved volume root is read-only and non-cascading, so it
			// never counts as a nesting parent; its own role conflicts still
			// fail through the distinct-grant and host-mount checks.
			continue
		}
		for _, rwPath := range g.RW {
			key := windowsPathKey(rwPath)
			if !windowsKeyUnder(key, roKey) {
				continue
			}
			if mxcNamedNestingAllowed(index, key, roKey, scoped) {
				continue
			}
			return fmt.Errorf("mxc grants: readwrite path %q is inside readonly path %q%s", rwPath, roPath, mxcHostMountSettingHint(index, key))
		}
	}
	return nil
}

// checkMXCROInsideRW rejects an RO path under an RW path unless the grant is
// named, as the scope's .git pointer, GitDir\commondir and user RO host mounts
// are.
func checkMXCROInsideRW(g mxcGrants, index mxcGrantKeyIndex) error {
	for _, roPath := range g.RO {
		roKey := windowsPathKey(roPath)
		if _, ok := index.volumeRoots[roKey]; ok {
			continue
		}
		if _, named := index.namedROInRW[roKey]; named {
			continue
		}
		for _, rwPath := range g.RW {
			if windowsKeyUnder(roKey, windowsPathKey(rwPath)) {
				return fmt.Errorf("mxc grants: readonly path %q is inside readwrite path %q%s", roPath, rwPath, mxcHostMountSettingHint(index, roKey))
			}
		}
	}
	return nil
}

// mxcNamedNestingAllowed reports whether a named RW grant may nest inside the
// RO path: only beneath the read-only project root or worktree, and never for
// a host mount in a scoped session (D16 exempts those in unscoped sessions).
func mxcNamedNestingAllowed(index mxcGrantKeyIndex, key, roKey string, scoped bool) bool {
	if _, named := index.namedRWInRO[key]; !named {
		return false
	}
	if roKey != index.roProject && roKey != index.roWorktree {
		return false
	}
	if _, isHostMount := index.rwHostMounts[key]; isHostMount && scoped {
		return false
	}
	return true
}

// checkMXCScopedHostMounts rejects an RW host mount that overlaps a scoped
// session's protected paths in either direction, mirroring the Linux
// validateWritableMounts check. Equality, containment and being contained all
// count: a mount above a protected path can rewrite it, and one below it
// writes into the checkout.
func checkMXCScopedHostMounts(g mxcGrants, scopeProtected []string) error {
	for _, mount := range g.RWHostMounts {
		key := windowsPathKey(mount)
		for _, protected := range scopeProtected {
			protectedKey := windowsPathKey(protected)
			if windowsKeyWithin(key, protectedKey) || windowsKeyWithin(protectedKey, key) {
				return fmt.Errorf("mxc grants: readwrite host mount %q overlaps sandbox scope path %q (sandbox.host_mounts)", mount, protected)
			}
		}
	}
	return nil
}

// mxcHostMountSettingHint names the configuration setting in a diagnostic when
// the path is a configured host mount, so the user knows what to change.
func mxcHostMountSettingHint(index mxcGrantKeyIndex, key string) string {
	if _, ok := index.rwHostMounts[key]; ok {
		return " (sandbox.host_mounts)"
	}
	if _, ok := index.roHostMounts[key]; ok {
		return " (sandbox.host_mounts)"
	}
	return ""
}

// windowsKeyWithin reports whether child is parent or lies beneath it. Both
// keys come from windowsPathKey, so case, separators and extended-length
// aliases are already folded; components are compared, so C:\work\proj2 is not
// inside C:\work\proj.
func windowsKeyWithin(child, parent string) bool {
	if parent == "" {
		return false
	}
	childParts := windowsKeyParts(child)
	parentParts := windowsKeyParts(parent)
	if len(childParts) < len(parentParts) {
		return false
	}
	for i := range parentParts {
		if childParts[i] != parentParts[i] {
			return false
		}
	}
	return true
}

// windowsKeyUnder reports whether child lies strictly beneath parent. Volume
// roots with and without their trailing separator are the same path.
func windowsKeyUnder(child, parent string) bool {
	if len(windowsKeyParts(child)) <= len(windowsKeyParts(parent)) {
		return false
	}
	return windowsKeyWithin(child, parent)
}

// windowsKeyParts splits a path key into components, dropping the separator
// that terminates a volume root so c:\ and c:\work share the c: component.
func windowsKeyParts(key string) []string {
	trimmed := strings.TrimSuffix(key, `\`)
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, `\`)
}
