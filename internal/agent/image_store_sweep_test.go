package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestImageStoreIndexWriteSweepsOnlyStaleIndexTemps proves the fsatomic sweep
// triggered by persistIndexLocked's first index write removes only orphan temp
// files for index.json and leaves images, the existing index, unrelated user
// files, and names outside the temp pattern untouched.
func TestImageStoreIndexWriteSweepsOnlyStaleIndexTemps(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sess")
	mustMkdir(t, dir)

	imagePath := filepath.Join(dir, "image-1000.png")
	old := time.Now().Add(-2 * time.Hour)
	kept := map[string]string{
		"image-1000.png":                "image bytes",
		"notes.txt":                     "user file",
		".tmp-index.json-fresh123":      "fresh temp",
		".tmp-index.json-123-456":       "hyphenated name",
		".tmp-image-1000.png-123456789": "different base",
	}
	for name, content := range kept {
		path := filepath.Join(dir, name)
		mustWrite(t, path, content)
		mtime := old
		if name == ".tmp-index.json-fresh123" {
			mtime = time.Now().Add(-30 * time.Minute)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
	}
	staleTemp := filepath.Join(dir, ".tmp-index.json-987654321")
	mustWrite(t, staleTemp, "stale temp")
	if err := os.Chtimes(staleTemp, old, old); err != nil {
		t.Fatalf("chtimes stale temp: %v", err)
	}
	staleDir := filepath.Join(dir, ".tmp-index.json-555555555")
	mustMkdir(t, staleDir)
	if err := os.Chtimes(staleDir, old, old); err != nil {
		t.Fatalf("chtimes stale dir: %v", err)
	}

	existing := imageIndex{Next: 2, Images: []ImageRef{{
		ID:        "img-1",
		FilePath:  imagePath,
		MediaType: "image/png",
		Width:     1,
		Height:    1,
		SizeBytes: len("image bytes"),
	}}}
	indexData, err := json.Marshal(existing)
	if err != nil {
		t.Fatalf("marshal existing index: %v", err)
	}
	mustWrite(t, filepath.Join(dir, imageIndexFilename), string(indexData))

	store := NewImageStore(root)
	if err := store.BindSession("sess", 1); err != nil {
		t.Fatalf("BindSession: %v", err)
	}
	added := store.Register("", "image/png", 2, 2, 4)

	if _, err := os.Lstat(staleTemp); !os.IsNotExist(err) {
		t.Errorf("stale index temp survived: err = %v", err)
	}
	for name, content := range kept {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s removed or unreadable: %v", name, err)
			continue
		}
		if string(data) != content {
			t.Errorf("%s content = %q, want %q", name, data, content)
		}
	}
	if info, err := os.Stat(staleDir); err != nil || !info.IsDir() {
		t.Errorf("stale temp directory removed: stat err = %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, imageIndexFilename))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	var idx imageIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("unmarshal index: %v", err)
	}
	if len(idx.Images) != 2 || idx.Images[0].ID != "img-1" || idx.Images[0].FilePath != imagePath || idx.Images[1].ID != added.ID {
		t.Errorf("index images = %+v, want existing img-1 then %s", idx.Images, added.ID)
	}
}
