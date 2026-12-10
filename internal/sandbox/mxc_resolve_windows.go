//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

// resolveMXCWindowsPath resolves a grant path to the policy spelling of its
// final path. An existing path resolves through a handle opened with normal
// reparse traversal, so a junction, an 8.3 short name, a subst drive or another
// case spelling folds to the object the OS opens, never to a guessed string. A
// path whose tail does not exist resolves through its nearest existing
// directory plus the missing components, which must be literal names the DOS
// spelling preserves. Everything else fails: an inaccessible object, an invalid
// name or a reparse point normal traversal could not follow is never treated as
// absent, and there is no lexical fallback.
func resolveMXCWindowsPath(path string) (string, error) {
	target, err := precheckMXCWindowsPath(path)
	if err != nil {
		return "", err
	}
	final, _, err := mxcOpenFinalPath(target)
	if err == nil {
		return final, nil
	}
	if !mxcMissingPath(err) {
		return "", fmt.Errorf("open %q: %w", target, err)
	}
	return mxcResolveMissingTail(target)
}

// precheckMXCWindowsPath validates the grant spelling before any handle is
// opened and returns the cleaned path used for resolution. validateWindowsAbsPath
// rejects relative paths, Win32 device namespaces, traversal and empty
// components; this adds the grant rules: an alternate data stream is not a
// directory, and a volume root must be complete.
func precheckMXCWindowsPath(path string) (string, error) {
	if err := validateWindowsAbsPath(path); err != nil {
		return "", err
	}
	cleaned := cleanWindowsPath(path)
	root, ok := windowsVolumeRoot(cleaned)
	if !ok {
		return "", fmt.Errorf("path %q is not an absolute drive or UNC path", path)
	}
	for _, name := range mxcTailComponents(cleaned, root) {
		if strings.ContainsRune(name, ':') {
			return "", fmt.Errorf("path %q has a %q component naming an alternate data stream", path, name)
		}
	}
	return cleaned, nil
}

// mxcFinalPath returns the validated policy spelling of an open handle's final
// path. windowsFinalPath calls GetFinalPathNameByHandle with flags 0, which is
// FILE_NAME_NORMALIZED|VOLUME_NAME_DOS (both zero), and drops the
// extended-length prefix it reports, so the result is a plain drive or UNC
// path. A handle that reports anything else, such as a volume without a DOS
// letter, fails: policy comparison never runs on an unverified spelling.
func mxcFinalPath(h windows.Handle) (string, error) {
	path, err := windowsFinalPath(h)
	if err != nil {
		return "", fmt.Errorf("final path: %w", err)
	}
	if err := validateWindowsAbsPath(path); err != nil {
		return "", fmt.Errorf("final path %q: %w", path, err)
	}
	if err := mxcCheckDOSComponents(path); err != nil {
		return "", err
	}
	return path, nil
}

// mxcOpenFinalPath opens an existing path for an attribute read, sharing it
// read/write/delete so resolution never blocks another session, and returns its
// final path and whether it is a directory. FILE_FLAG_BACKUP_SEMANTICS lets the
// path name a directory itself, and reparse points are followed, so the final
// path is the target resolution will actually use. Every opened handle is
// closed, and a close failure is part of the result.
func mxcOpenFinalPath(path string) (string, bool, error) {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false, fmt.Errorf("encode path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(pathp, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", false, err
	}
	final, finalErr := mxcFinalPath(handle)
	var info windows.ByHandleFileInformation
	if finalErr == nil {
		finalErr = windows.GetFileInformationByHandle(handle, &info)
	}
	closeErr := windows.CloseHandle(handle)
	if finalErr != nil {
		return "", false, errors.Join(finalErr, closeErr)
	}
	if closeErr != nil {
		return "", false, fmt.Errorf("close %q: %w", path, closeErr)
	}
	return final, info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, nil
}

// mxcResolveMissingTail resolves a path whose full spelling reported a genuine
// not-found. It walks down from the volume root to the deepest prefix that
// opens, then appends the missing components to that prefix's final path. Only
// not-found results peel; before the first missing component counts as absent,
// it is opened without following a reparse point, so a broken or unreadable
// link fails instead of passing as a missing path.
func mxcResolveMissingTail(path string) (string, error) {
	root, ok := windowsVolumeRoot(path)
	if !ok {
		return "", fmt.Errorf("path %q is not an absolute drive or UNC path", path)
	}
	components := mxcTailComponents(path, root)
	for i := len(components) - 1; i >= 0; i-- {
		prefix := mxcJoinFinalPath(root, strings.Join(components[:i], `\`))
		final, isDir, err := mxcOpenFinalPath(prefix)
		if err != nil {
			if mxcMissingPath(err) {
				continue
			}
			return "", fmt.Errorf("inspect %q: %w", prefix, err)
		}
		if !isDir {
			return "", fmt.Errorf("%q is not a directory", prefix)
		}
		if err := mxcRejectUnresolvedReparse(prefix, components[i]); err != nil {
			return "", err
		}
		for _, name := range components[i:] {
			if err := mxcCheckDOSComponent(name); err != nil {
				return "", fmt.Errorf("missing path %q: %w", path, err)
			}
		}
		return mxcJoinFinalPath(final, strings.Join(components[i:], `\`)), nil
	}
	return "", fmt.Errorf("no directory component of %q exists", path)
}

// mxcRejectUnresolvedReparse fails when dir\name exists as an object that
// normal traversal could not open. Opening it with FILE_FLAG_OPEN_REPARSE_POINT
// inspects the link itself, so a reparse point whose target is missing or
// unreadable is never mistaken for an absent path.
func mxcRejectUnresolvedReparse(dir, name string) error {
	path := mxcJoinFinalPath(dir, name)
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(pathp, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if mxcMissingPath(err) {
			return nil
		}
		return fmt.Errorf("inspect %q: %w", path, err)
	}
	if err := windows.CloseHandle(handle); err != nil {
		return fmt.Errorf("close %q: %w", path, err)
	}
	return fmt.Errorf("%q exists but does not resolve through normal traversal", path)
}

// mxcMissingPath reports the only two failures that prove a path is absent
// rather than inaccessible. Any other failure must not peel.
func mxcMissingPath(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

// mxcCheckDOSComponents rejects components of a DOS path whose ordinary Win32
// spelling could name a different object: Win32 drops a trailing dot or space,
// expands wildcards, treats a colon as an alternate data stream, and still opens
// a reserved device name inside any directory. It runs on every resolved path,
// because an extended-length input can name an object Win32 cannot spell, and on
// every unresolved component of a missing suffix.
func mxcCheckDOSComponents(path string) error {
	cleaned := cleanWindowsPath(path)
	root, ok := windowsVolumeRoot(cleaned)
	if !ok {
		return fmt.Errorf("path %q is not an absolute drive or UNC path", path)
	}
	for _, name := range mxcTailComponents(cleaned, root) {
		if err := mxcCheckDOSComponent(name); err != nil {
			return fmt.Errorf("path %q: %w", path, err)
		}
	}
	return nil
}

// mxcCheckDOSComponent rejects one ordinary path component whose Win32
// spelling is not a literal file or directory name.
func mxcCheckDOSComponent(name string) error {
	switch name {
	case "":
		return errors.New("path has an empty component")
	case ".", "..":
		return fmt.Errorf("path component %q is not a literal name", name)
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return fmt.Errorf("path component %q ends with a dot or space, which Win32 drops", name)
	}
	if strings.ContainsAny(name, "<>:\"|?*") {
		return fmt.Errorf("path component %q contains a character Win32 interprets", name)
	}
	for _, r := range name {
		if r < 0x20 {
			return fmt.Errorf("path component %q contains a control character", name)
		}
	}
	if mxcReservedDOSName(name) {
		return fmt.Errorf("path component %q names a Win32 device", name)
	}
	return nil
}

// mxcReservedDOSName reports whether name, with or without an extension, is a
// Win32 device name. Those open the device inside any directory, so a DOS path
// spelled that way cannot name a file.
func mxcReservedDOSName(name string) bool {
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$":
		return true
	}
	if len(base) == 4 {
		switch strings.ToUpper(base[:3]) {
		case "COM", "LPT":
			return base[3] >= '1' && base[3] <= '9'
		}
	}
	return false
}

// mxcTailComponents returns the components of cleaned below its volume root.
// root is always a literal prefix of a cleaned path.
func mxcTailComponents(cleaned, root string) []string {
	tail := strings.TrimPrefix(cleaned, root)
	if tail == "" {
		return nil
	}
	return strings.Split(tail, `\`)
}

// mxcJoinFinalPath appends tail to the directory dir with exactly one
// separator. dir may be a volume root that already ends in one.
func mxcJoinFinalPath(dir, tail string) string {
	if tail == "" {
		return dir
	}
	return strings.TrimRight(dir, `\`) + `\` + tail
}
