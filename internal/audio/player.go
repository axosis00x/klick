// package audio provides a lightweight system audio backend.
package audio

import (
	"fmt"
	"math/rand"
	"os/exec"
	"path/filepath"
	"sync"

	"klick/internal/config"
)

// player uses the user's pipewire/pulseaudio command line player. sound files
// are resolved once at startup; playback is asynchronous so input reads never
// wait for audio completion.
type Player struct {
	dir      string
	sounds   map[uint16]string
	defaults []string
	mu       sync.Mutex
	rng      *rand.Rand
	sem      chan struct{}
}

func New(pack *config.Pack, dir string) (*Player, error) {
	p := &Player{dir: dir, sounds: make(map[uint16]string), rng: rand.New(rand.NewSource(1)), sem: make(chan struct{}, 32)}
	for _, f := range pack.Defaults {
		p.defaults = append(p.defaults, filepath.Join(dir, f))
	}
	for code, f := range pack.Mappings {
		p.sounds[code] = filepath.Join(dir, f)
	}
	if len(p.defaults) == 0 && len(p.sounds) == 0 {
		return nil, fmt.Errorf("sound pack has no mapped or default sounds")
	}
	return p, nil
}

func (p *Player) Play(code uint16) {
	path := p.sounds[code]
	if path == "" && len(p.defaults) > 0 {
		p.mu.Lock()
		path = p.defaults[p.rng.Intn(len(p.defaults))]
		p.mu.Unlock()
	}
	if path == "" {
		return
	}
	select {
	case p.sem <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-p.sem }()
		cmd := exec.Command("pw-play", path)
		if err := cmd.Run(); err != nil {
			_ = exec.Command("paplay", path).Run()
		}
	}()
}
func (*Player) Close() error { return nil }
