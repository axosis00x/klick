// package audio provides persistent PipeWire playback for klick.
package audio

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"

	"klick/internal/config"
)

const sampleRate = "48000"

// Player keeps one PipeWire playback stream open and pre-decodes pack sounds.
type Player struct {
	sounds   map[uint16][]byte
	defaults [][]byte
	input    io.WriteCloser
	command  *exec.Cmd
	mu       sync.Mutex
	rng      *rand.Rand
	queue    chan []byte
	done     chan struct{}
	dropped  atomic.Uint64
}

func New(pack *config.Pack, dir string) (*Player, error) {
	p := &Player{sounds: make(map[uint16][]byte), rng: rand.New(rand.NewSource(1)), queue: make(chan []byte, 64), done: make(chan struct{})}
	cache := make(map[string][]byte)
	decode := func(name string) ([]byte, error) {
		if pcm, ok := cache[name]; ok {
			return pcm, nil
		}
		path := filepath.Join(dir, name)
		cmd := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "s16le", "-acodec", "pcm_s16le", "-ar", sampleRate, "-ac", "2", "pipe:1")
		pcm, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", name, err)
		}
		cache[name] = pcm
		return pcm, nil
	}
	for _, name := range pack.Defaults {
		pcm, err := decode(name)
		if err != nil {
			log.Printf("sound %q skipped: %v", name, err)
			continue
		}
		p.defaults = append(p.defaults, pcm)
	}
	for code, name := range pack.Mappings {
		pcm, err := decode(name)
		if err != nil {
			log.Printf("sound %q skipped: %v", name, err)
			continue
		}
		p.sounds[code] = pcm
	}
	if len(p.sounds) == 0 && len(p.defaults) == 0 {
		return nil, fmt.Errorf("sound pack contains no decodable sounds")
	}
	cmd := exec.Command("pw-cat", "--playback", "--raw", "--format", "s16", "--rate", sampleRate, "--channels", "2", "--latency", "10ms", "--properties", "application.name=klick,application.process.binary=klick,media.name=klick keyboard sounds,media.role=Game", "-")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start PipeWire playback stream: %w", err)
	}
	p.input, p.command = stdin, cmd
	go func() {
		defer close(p.done)
		for pcm := range p.queue {
			_, _ = io.Copy(p.input, bytes.NewReader(pcm))
		}
	}()
	return p, nil
}

func (p *Player) Play(code uint16) {
	pcm := p.sounds[code]
	if len(pcm) == 0 && len(p.defaults) > 0 {
		p.mu.Lock()
		pcm = p.defaults[p.rng.Intn(len(p.defaults))]
		p.mu.Unlock()
	}
	if len(pcm) == 0 {
		return
	}
	select {
	case p.queue <- pcm:
	default:
		p.dropped.Add(1)
	}
}

func (p *Player) Close() error {
	if p.input != nil {
		close(p.queue)
		<-p.done
		_ = p.input.Close()
	}
	if p.command != nil {
		err := p.command.Wait()
		if n := p.dropped.Load(); n > 0 {
			log.Printf("dropped %d sounds because the playback queue was full", n)
		}
		return err
	}
	return nil
}
