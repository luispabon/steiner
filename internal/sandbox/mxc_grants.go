package sandbox

import (
	"errors"
	"fmt"

	"github.com/luispabon/steiner/internal/config"
)

// mxcGrantInput holds the per-call inputs for the MXC grant lists. Callers
// derive PlanDirs, GitWritable and ScopeCommonDirs from the same helpers the
// Linux backend uses; everything not granted here is read-only under MXC.
type mxcGrantInput struct {
	Root            string
	WriteRoot       string
	Scope           *WriteScope
	ReadOnlyProject bool
	TmpDir          string
	HomeDir         string
	PrivateCacheDir string
	BindHostCache   bool
	HostCacheDirs   []string
	GitRoot         string
	HostMounts      []config.HostMount
	PlanDirs        []string
	GitWritable     []string
	ScopeCommonDirs []string
	// ExtraWritableRoots are the validated extra roots, granted as ordinary
	// writable paths in build mode and ordinary read-only paths in read-only
	// mode, mirroring the Linux bind arguments.
	ExtraWritableRoots []string
}

// mxcGrants is the writable/read-only split of one MXC policy plus the
// provenance the canonical validator needs: NamedRWInRO and NamedROInRW name
// the grants allowed to nest across the two lists, and the remaining fields
// say why a path was granted so later checks can tighten a rule (an RW path is
// never allowed inside GitRoot or an RO host mount, and volume roots are
// excluded from nesting checks).
type mxcGrants struct {
	RW, RO                   []string
	NamedRWInRO, NamedROInRW []string

	// ROProject and ROWorktree hold the read-only project root (unscoped
	// read-only mode) and read-only worktree (scoped read-only mode). They
	// scope the nesting exemption for plan, git metadata and tool-state
	// grants; a named RW grant inside any other RO path is still an error.
	ROProject, ROWorktree string

	GitRoot                    string
	RWHostMounts, ROHostMounts []string
	VolumeRoots                []string
}

// computeMXCGrants maps the session's writable intents onto MXC policy grants,
// mirroring the Linux bind arguments. It is pure string logic: it validates
// path syntax and records provenance, but resolves nothing on disk.
func computeMXCGrants(in mxcGrantInput) (mxcGrants, error) {
	if in.Root == "" {
		return mxcGrants{}, errors.New("mxc grants: project root is empty")
	}
	if err := validateWindowsAbsPath(in.Root); err != nil {
		return mxcGrants{}, fmt.Errorf("mxc grants project root: %w", err)
	}
	if in.Scope != nil && in.WriteRoot == "" {
		return mxcGrants{}, errors.New("mxc grants: scoped writes require a write root")
	}
	var b mxcGrantBuilder
	if in.Scope != nil {
		b.addScoped(in)
	} else {
		b.addUnscoped(in)
	}
	b.addExtraWritableRoots(in)
	b.addState(in)
	b.addHostMounts(in.HostMounts)
	b.add("git root", in.GitRoot, false, true)
	b.grants.GitRoot = cleanWindowsPath(in.GitRoot)
	b.addVolumeRoots()
	if b.err != nil {
		return mxcGrants{}, b.err
	}
	grants := b.grants
	grants.RW = dedupeWindowsPaths(grants.RW)
	grants.RO = dedupeWindowsPaths(grants.RO)
	grants.NamedRWInRO = dedupeWindowsPaths(grants.NamedRWInRO)
	grants.NamedROInRW = dedupeWindowsPaths(grants.NamedROInRW)
	grants.RWHostMounts = dedupeWindowsPaths(grants.RWHostMounts)
	grants.ROHostMounts = dedupeWindowsPaths(grants.ROHostMounts)
	grants.VolumeRoots = dedupeWindowsPaths(grants.VolumeRoots)
	return grants, nil
}

// mxcGrantBuilder accumulates grants, keeping the first invalid path error.
type mxcGrantBuilder struct {
	grants mxcGrants
	err    error
}

func (b *mxcGrantBuilder) add(label, path string, rw, named bool) {
	if b.err != nil || path == "" {
		return
	}
	if err := validateWindowsAbsPath(path); err != nil {
		b.err = fmt.Errorf("mxc grants %s: %w", label, err)
		return
	}
	if rw {
		b.grants.RW = append(b.grants.RW, path)
		if named {
			b.grants.NamedRWInRO = append(b.grants.NamedRWInRO, path)
		}
		return
	}
	b.grants.RO = append(b.grants.RO, path)
	if named {
		b.grants.NamedROInRW = append(b.grants.NamedROInRW, path)
	}
}

func (b *mxcGrantBuilder) addUnscoped(in mxcGrantInput) {
	if !in.ReadOnlyProject {
		b.add("project root", in.Root, true, false)
		return
	}
	b.add("project root", in.Root, false, false)
	if b.err == nil {
		b.grants.ROProject = cleanWindowsPath(in.Root)
	}
	for _, dir := range in.PlanDirs {
		b.add("plan writable dir", dir, true, true)
	}
	for _, dir := range in.GitWritable {
		b.add("git writable path", dir, true, true)
	}
}

func (b *mxcGrantBuilder) addScoped(in mxcGrantInput) {
	b.add("write root", in.WriteRoot, !in.ReadOnlyProject, false)
	if in.ReadOnlyProject {
		if b.err == nil {
			b.grants.ROWorktree = cleanWindowsPath(in.WriteRoot)
		}
		for _, dir := range in.PlanDirs {
			b.add("plan writable dir", dir, true, true)
		}
	}
	// The worktree pointer and its commondir stay read-only inside the writable
	// worktree; MXC gives the more specific entry precedence.
	b.add("worktree git pointer", joinWindowsPath(in.WriteRoot, ".git"), false, true)
	b.add("git common dir pointer", joinWindowsPath(in.Scope.GitDir, "commondir"), false, true)
	for _, dir := range in.ScopeCommonDirs {
		b.add("git common dir", dir, true, in.ReadOnlyProject)
	}
	b.add("worktree git dir", in.Scope.GitDir, true, in.ReadOnlyProject)
}

// addExtraWritableRoots grants every validated extra root as an ordinary
// writable path in build mode or ordinary read-only path in read-only mode.
// They are never named nesting grants, so the existing conflict and nesting
// rules still apply to them.
func (b *mxcGrantBuilder) addExtraWritableRoots(in mxcGrantInput) {
	for _, root := range in.ExtraWritableRoots {
		b.add("extra writable root", root, !in.ReadOnlyProject, false)
	}
}

func (b *mxcGrantBuilder) addState(in mxcGrantInput) {
	b.add("sandbox tmp dir", in.TmpDir, true, true)
	b.add("sandbox home dir", in.HomeDir, true, true)
	if in.BindHostCache {
		for _, dir := range in.HostCacheDirs {
			b.add("host cache dir", dir, true, true)
		}
		return
	}
	b.add("private cache dir", in.PrivateCacheDir, true, true)
}

// addHostMounts grants the configured host mounts. A mount with an empty path
// is a configuration error: recording it would claim provenance for a path
// that was never granted, and skipping it would drop the mount silently.
func (b *mxcGrantBuilder) addHostMounts(mounts []config.HostMount) {
	if b.err != nil {
		return
	}
	for _, mount := range mounts {
		if mount.Path == "" {
			b.err = errors.New("mxc grants: sandbox.host_mounts path is empty")
			return
		}
		if mount.Mode == "rw" {
			b.add("rw host mount", mount.Path, true, true)
			if b.err != nil {
				return
			}
			b.grants.RWHostMounts = append(b.grants.RWHostMounts, mount.Path)
			continue
		}
		b.add("ro host mount", mount.Path, false, true)
		if b.err != nil {
			return
		}
		b.grants.ROHostMounts = append(b.grants.ROHostMounts, mount.Path)
	}
}

// addVolumeRoots grants each referenced drive or share read-only and
// non-cascading; MSYS tools and Windows itself resolve paths through them.
func (b *mxcGrantBuilder) addVolumeRoots() {
	entries := append(append([]string{}, b.grants.RW...), b.grants.RO...)
	for _, path := range entries {
		root, ok := windowsVolumeRoot(path)
		if !ok {
			continue
		}
		b.grants.VolumeRoots = append(b.grants.VolumeRoots, root)
		b.add("volume root", root, false, true)
	}
}
