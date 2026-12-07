//go:build windows

package diagnostics

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRotationSucceedsWhilePeerHoldsStream pins the documented Windows
// behaviour for a rotation that moves only the active file: a peer writer's
// handle shares delete, so it does not block that move into generation 1, and
// the rotating writer recovers with the expected records in place. The shift of
// already-existing generations is not covered.
func TestRotationSucceedsWhilePeerHoldsStream(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool.jsonl")
	padToCap(t, path)

	// A second instance's append handle, opened the way the writer opens the
	// stream: sharing read, write and delete.
	peer, err := openStreamFile(path)
	if err != nil {
		t.Fatalf("open peer stream handle: %v", err)
	}
	defer func() {
		// Best-effort: the handle only models a peer.
		_ = peer.Close()
	}()

	w, err := New(Options{Dir: dir, Streams: Streams{Tool: true}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	w.Write(Record{Kind: KindTool, AgentID: "rotated"})

	if w.warned {
		t.Fatal("writer warned, want the peer's share-delete handle to leave the rotation unblocked")
	}
	if got := fileSize(t, generationPath(path, 1)); got != maxStreamBytes {
		t.Errorf("generation 1 size = %d, want the padded active file moved there at %d", got, maxStreamBytes)
	}
	if got := rotationArtefacts(t, dir); len(got) != 0 {
		t.Errorf("rotation artefacts = %v, want none", got)
	}
	records := readTailRecords(t, path)
	if len(records) != 1 || records[0].AgentID != "rotated" {
		t.Fatalf("active records = %+v, want the rotation's record in the fresh file", records)
	}

	// The renames moved the file the peer holds, so the same handle now names
	// the new generation, where a reader finds the expected records.
	peerInfo, err := peer.Stat()
	if err != nil {
		t.Fatalf("stat peer handle: %v", err)
	}
	genInfo, err := os.Stat(generationPath(path, 1))
	if err != nil {
		t.Fatalf("stat generation 1: %v", err)
	}
	if !os.SameFile(peerInfo, genInfo) {
		t.Error("peer handle does not name generation 1 after rotation")
	}

	w.Write(Record{Kind: KindTool, AgentID: "after-rotation"})
	records = readTailRecords(t, path)
	if len(records) != 2 || records[1].AgentID != "after-rotation" {
		t.Fatalf("active records after recovery = %+v, want the writer appending to the fresh file", records)
	}
	if got := fileSize(t, generationPath(path, 1)); got != maxStreamBytes {
		t.Errorf("generation 1 size = %d after another record, want it unchanged at %d", got, maxStreamBytes)
	}
}
