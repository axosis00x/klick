package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadTranslatesMechvibesCodes(t *testing.T) {
	dir := t.TempDir()
	data := `{"defaults":["d.wav"],"mappings":{"30":"a.wav","57416":"up.wav","3613":"old.wav","97":"rctrl.wav"}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	pack, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[uint16]string{30: "a.wav", 103: "up.wav", 97: "rctrl.wav", 57416: "", 3613: ""} {
		if got := pack.Mappings[code]; got != want {
			t.Errorf("code %d = %q, want %q", code, got, want)
		}
	}
}

func TestBundledPacks(t *testing.T) {
	root := filepath.Join("..", "..", "assets", "soundpacks")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		pack, err := Load(dir)
		if err != nil {
			t.Errorf("%s: %v", entry.Name(), err)
			continue
		}
		if pack.Mappings[103] == "" {
			t.Errorf("%s: up arrow is not mapped", entry.Name())
		}
		files := append([]string{}, pack.Defaults...)
		for _, file := range pack.Mappings {
			files = append(files, file)
		}
		for _, file := range files {
			if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
				t.Errorf("%s: %v", entry.Name(), err)
			}
		}
	}
}
