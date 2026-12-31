package audio

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDecodeCacheIsKeyedByContent(t *testing.T) {
	cache, source := t.TempDir(), []byte("not real audio")
	want := []byte{1, 2, 3, 4}
	entry := filepath.Join(cache, fmt.Sprintf("%x.pcm", sha256.Sum256(source)))
	writeCache(entry, want)
	for range 2 {
		path := filepath.Join(t.TempDir(), "a.wav")
		if err := os.WriteFile(path, source, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := decode(path, cache); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("decode = %v, %v", got, err)
		}
	}
}

func TestPruneCache(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	for _, name := range []string{"old.pcm", "old.pcm.tmp-1", "new.pcm", "other.txt"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if name != "new.pcm" {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	pruneCache(dir, time.Now().Add(-time.Hour))
	for name, want := range map[string]bool{"old.pcm": false, "old.pcm.tmp-1": false, "new.pcm": true, "other.txt": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if (err == nil) != want {
			t.Errorf("%s: kept = %v, want %v", name, err == nil, want)
		}
	}
}
