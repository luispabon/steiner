//go:build windows

package builtin

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"syscall"
)

// savePlatform stores the artifact through an os.Root anchored at workDir.
// Root operations are relative to the opened directory handle, so they stay in
// that directory object even if its path is later renamed; they are not bound
// to a lexical path under workDir. Each component is rejected when Lstat shows
// a reparse attribute (symlink, junction, or another reparse point) or a plain
// file, and the directory opened for it must be the same object Lstat reported.
func (s *bashArtifactStore) savePlatform(body []byte) (string, error) {
	root, err := os.OpenRoot(s.workDir)
	if err != nil {
		return "", fmt.Errorf("open bash artifact root: %w", err)
	}
	defer root.Close() //nolint:errcheck // read-only trust anchor; nothing to flush

	leaf, leafInfo, err := openArtifactLeaf(root, true)
	if err != nil {
		return "", err
	}
	defer leaf.Close() //nolint:errcheck // read-only directory handle

	s.runHook("before-create", "")
	for range bashArtifactAttempts {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("generate bash artifact name: %w", err)
		}
		name := hex.EncodeToString(buf[:]) + ".log"
		// Root.OpenFile passes FILE_CREATE with FILE_OPEN_REPARSE_POINT on
		// Windows, so an existing name is never followed or truncated.
		f, err := leaf.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("create bash artifact: %w", err)
		}
		return s.finishArtifact(leaf, leafInfo, f, name, body)
	}
	return "", errors.New("create bash artifact: name collisions exhausted")
}

// finishArtifact writes body, then verifies that the name still refers to the
// regular file we wrote and that a freshly opened workDir root still resolves,
// without following reparse points, to the directory the file was created in.
// The file handle stays open until verification so the file identity cannot be
// recycled.
func (s *bashArtifactStore) finishArtifact(leaf *os.Root, leafInfo fs.FileInfo, f *os.File, name string, body []byte) (string, error) {
	defer f.Close() //nolint:errcheck // handle released after verification; write errors are checked below

	own, err := f.Stat()
	if err != nil {
		// Deleting by name cannot prove the entry is still ours, so leave it: a
		// stray file is better than removing a substituted one.
		return "", fmt.Errorf("stat bash artifact: %w", err)
	}
	// removeOwn removes name only while it still refers to our file. The
	// Lstat/Remove window is inherent to name-based deletion: Remove never
	// follows a reparse point, but a regular-file substitute renamed into place
	// in that window could be unlinked.
	removeOwn := func() {
		if sameArtifactFile(leaf, name, own) {
			_ = leaf.Remove(name) // best-effort cleanup of our own file
		}
	}
	if _, err := f.Write(body); err != nil {
		removeOwn()
		return "", fmt.Errorf("write bash artifact: %w", err)
	}

	s.runHook("before-verify", name)
	if !sameArtifactFile(leaf, name, own) {
		return "", errors.New("bash artifact was replaced or removed during write; artifact discarded")
	}
	checkRoot, err := os.OpenRoot(s.workDir)
	if err != nil {
		removeOwn()
		return "", fmt.Errorf("verify bash artifact path: %w", err)
	}
	defer checkRoot.Close() //nolint:errcheck // read-only directory handle
	check, checkInfo, err := openArtifactLeaf(checkRoot, false)
	if err != nil {
		removeOwn()
		return "", fmt.Errorf("verify bash artifact path: %w", err)
	}
	defer check.Close() //nolint:errcheck // read-only directory handle
	if !os.SameFile(leafInfo, checkInfo) {
		removeOwn()
		return "", errors.New("bash artifact directory was replaced during write; artifact discarded")
	}
	if err := f.Close(); err != nil {
		removeOwn()
		return "", fmt.Errorf("close bash artifact: %w", err)
	}
	return path.Join(path.Join(bashArtifactDirs...), name), nil
}

// sameArtifactFile reports whether name in dir (not following reparse points)
// is a regular file that identifies as want. A small window remains between
// this check and a following Remove; it only matters to cleanup.
func sameArtifactFile(dir *os.Root, name string, want fs.FileInfo) bool {
	got, err := dir.Lstat(name)
	if err != nil {
		return false
	}
	return got.Mode().IsRegular() && os.SameFile(got, want)
}

// openArtifactLeaf walks bashArtifactDirs from the given workDir root, optionally
// creating missing directories with mode 0700, and returns a handle and
// identity for the leaf directory. workDir itself is the trust anchor.
func openArtifactLeaf(root *os.Root, create bool) (*os.Root, fs.FileInfo, error) {
	cur := root
	var curInfo fs.FileInfo
	owned := false
	for _, part := range bashArtifactDirs {
		next, info, err := openArtifactChild(cur, part, create)
		if owned {
			_ = cur.Close() // parent handle no longer needed
		}
		if err != nil {
			return nil, nil, err
		}
		cur, curInfo, owned = next, info, true
	}
	return cur, curInfo, nil
}

// openArtifactChild creates name when missing and opens it as a rooted
// directory. A reparse point or plain file is refused even when it points
// inside the root, and the opened handle must still be the same object Lstat
// reported.
func openArtifactChild(parent *os.Root, name string, create bool) (*os.Root, fs.FileInfo, error) {
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) && create {
		// Windows maps 0700 to a writable directory; ACL inheritance applies.
		if mkErr := parent.Mkdir(name, 0o700); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return nil, nil, fmt.Errorf("create bash artifact dir %s: %w", name, mkErr)
		}
		info, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open bash artifact dir %s (reparse points and non-directories are refused): %w", name, err)
	}
	if !isPlainDirectory(info) {
		return nil, nil, fmt.Errorf("open bash artifact dir %s (reparse points and non-directories are refused): not a plain directory", name)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, nil, fmt.Errorf("open bash artifact dir %s (reparse points and non-directories are refused): %w", name, err)
	}
	opened, err := child.Stat(".")
	if err != nil {
		_ = child.Close()
		return nil, nil, fmt.Errorf("stat opened bash artifact dir %s: %w", name, err)
	}
	if !os.SameFile(info, opened) {
		_ = child.Close()
		return nil, nil, fmt.Errorf("open bash artifact dir %s: directory changed while opening; refusing to use it", name)
	}
	return child, opened, nil
}

// isPlainDirectory reports whether info describes a directory that is not a
// reparse point. Name-surrogate reparse points show as ModeSymlink or
// ModeIrregular, but with GODEBUG=winsymlink=0 a non-surrogate directory
// reparse point reports ModeDir, so the attribute bit is checked directly. A
// FileInfo of an unexpected type is refused rather than trusted.
func isPlainDirectory(info fs.FileInfo) bool {
	if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || !info.IsDir() {
		return false
	}
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
