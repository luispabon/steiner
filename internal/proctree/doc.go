// Package proctree provides process-tree termination for started commands.
//
// On Windows, Attach adds an already-started process to a Job Object. This is
// best-effort: the process can spawn descendants before attachment completes.
// On other platforms, callers retain their existing process-group handling.
package proctree
