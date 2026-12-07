//go:build windows

package prefs

// syncDir reports success without flushing the directory. Windows opens a
// directory only through a handle that FlushFileBuffers rejects, so fsync(2)'s
// directory guarantee has no portable equivalent. NTFS journals the metadata
// update, which makes the rename survive a process crash, but the journal is
// only flushed on its own schedule, so a power loss or bugcheck can still undo
// the rename.
func syncDir(string) error { return nil }
