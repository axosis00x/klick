package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "settings.json")
	want := Settings{ActivePack: "test_pack", EnableTrackpads: true}
	if err := SaveSettings(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadPackRejectsInvalidKeyCode(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"defaults":["key.wav"],"mappings":{"not-a-code":"key.wav"}}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("expected invalid keycode error")
	}
}

func TestLoadPackReadsMappings(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"defaults":["key.wav"],"mappings":{"30":"a.wav"}}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	pack, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if pack.Mappings[30] != "a.wav" || len(pack.Defaults) != 1 {
		t.Fatalf("unexpected pack: %+v", pack)
	}
}
