package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

type Pack struct {
	Defaults []string          `json:"defaults"`
	Mappings map[uint16]string `json:"-"`
}

// mechvibesToEvdev translates the libuiohook key codes used by Mechvibes sound
// packs to Linux evdev codes.
var mechvibesToEvdev = map[uint16]uint16{
	3597:  117, // keypad equals
	3612:  96,  // keypad enter
	3613:  97,  // right ctrl
	3637:  98,  // keypad slash
	3639:  99,  // print screen
	3640:  100, // right alt
	3653:  119, // pause
	3655:  102, // home
	3657:  104, // page up
	3663:  107, // end
	3665:  109, // page down
	3666:  110, // insert
	3667:  111, // delete
	3675:  125, // left super
	3676:  126, // right super
	3677:  127, // menu
	57416: 103, // up
	57419: 105, // left
	57421: 106, // right
	57424: 108, // down
}

type Settings struct {
	ActivePack      string `json:"active_pack"`
	EnableTrackpads bool   `json:"enable_trackpads"`
}

func SaveSettings(path string, settings Settings) error {
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func LoadSettings(path string) (Settings, error) {
	var settings Settings
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return settings, nil
	}
	if err != nil {
		return settings, fmt.Errorf("read settings: %w", err)
	}
	if err := json.Unmarshal(b, &settings); err != nil {
		return settings, fmt.Errorf("parse settings: %w", err)
	}
	return settings, nil
}

func Load(dir string) (*Pack, error) {
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("read sound pack config: %w", err)
	}
	var raw struct {
		Defaults []string          `json:"defaults"`
		Mappings map[string]string `json:"mappings"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("parse sound pack config: %w", err)
	}
	p := &Pack{Defaults: raw.Defaults, Mappings: make(map[uint16]string)}
	for k, v := range raw.Mappings {
		n, err := strconv.ParseUint(k, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid keycode %q", k)
		}
		p.Mappings[uint16(n)] = v
	}
	for from, to := range mechvibesToEvdev {
		if name, ok := p.Mappings[from]; ok {
			if _, exists := p.Mappings[to]; !exists {
				p.Mappings[to] = name
			}
			delete(p.Mappings, from)
		}
	}
	return p, nil
}
