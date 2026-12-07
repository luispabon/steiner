package builtin

import (
	"fmt"
)

const (
	// bashArtifactMaxBytes is the largest body saveBashArtifact accepts.
	bashArtifactMaxBytes = 1048576
	// bashArtifactAttempts bounds retries on a (practically impossible) name collision.
	bashArtifactAttempts = 4
)

var bashArtifactDirs = []string{toolArtifactSteinerDir, toolArtifactTmpDir, bashArtifactDir}

// saveBashArtifact writes body to a new private file under
// .steiner/tmp/bash-output/ inside workDir and returns its workDir-relative
// slash path.
//
// Guarantees (unix): every directory component is opened with O_NOFOLLOW
// relative to its parent descriptor, so a symlink at any component is refused
// (even one staying inside workDir). The file is created relative to the opened
// leaf directory descriptor, so it can never land in a directory substituted
// after the open. After writing, the path is re-resolved without following
// symlinks and must reach the same directory, and the file name must still
// refer to the same regular-file inode that was written; otherwise an error is
// returned. Cleanup unlinks a name only when a fresh check still finds our own
// inode there, except after a failed Fstat of the just-created file, where it
// unlinks that name without an identity check; the check and the unlink are
// separate operations, so an entry substituted between them is removed instead.
// The leaf directory is forced to mode 0700 (failing if it is not owned by the
// current user); .steiner and .steiner/tmp keep their existing permissions.
// Not guaranteed: if the directories are renamed away and back, or workDir
// itself is swapped, the check cannot tell.
//
// Guarantees (windows): directories are opened with os.Root relative to
// workDir, and every component is refused when Lstat reports a reparse point
// (symlink or junction) or a plain file, even one staying inside workDir. The
// workDir itself is opened with os.OpenRoot, which follows a link or junction
// at workDir: that path is the caller-supplied trust anchor. The opened
// directory must still be the object Lstat reported, and the leaf is re-walked
// from a freshly opened workDir root before the artifact is accepted and again
// after the write, so a swap of a checked path is detected. Cleanup deletes a
// name only while its identity check still matches the file written; that
// check and the delete are separate operations, so an entry substituted
// between them can be removed (never the target a link points at). Unlike Unix,
// Windows never checks directory ownership: 0700 and 0600 are passed to Mkdir
// and OpenFile, but Windows applies ACL inheritance, so access follows the ACLs
// inherited from each parent directory, or the creator's default DACL when the
// parent has no inheritable entries, and those modes give no Unix-style
// privacy. os.Root binds operations to the opened directory object: if that
// directory is moved elsewhere after it is opened, the handle follows it there.
// The guarantee is confinement to the opened directories, not to their future
// paths under workDir, and no guarantee is made about where the returned path
// points after verification returns.
//
// On other platforms saveBashArtifact always fails: savePlatform in
// bash_artifact_other.go returns an error. Supporting another platform needs
// its own race-free no-follow directory traversal.
func saveBashArtifact(workDir string, body []byte) (string, error) {
	return (&bashArtifactStore{workDir: workDir}).save(body)
}

// bashArtifactStore saves artifacts under workDir. hook is a test seam called
// at named stages ("before-create", "after-create" and "after-write" in the
// windows store, and "before-verify") with the artifact file name (empty before
// creation); it is nil in production.
type bashArtifactStore struct {
	workDir string
	hook    func(stage, name string)
}

func (s *bashArtifactStore) runHook(stage, name string) {
	if s.hook != nil {
		s.hook(stage, name)
	}
}

func (s *bashArtifactStore) save(body []byte) (string, error) {
	if len(body) > bashArtifactMaxBytes {
		return "", fmt.Errorf("bash artifact too large: %d bytes exceeds %d", len(body), bashArtifactMaxBytes)
	}
	return s.savePlatform(body)
}
