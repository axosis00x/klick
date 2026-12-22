// package audio provides persistent PipeWire playback for klick.
package audio

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"klick/internal/config"
)

const sampleRate = "48000"
const frameSamples = 240 // five milliseconds at 48 kHz
const frameBytes = frameSamples * 2 * 2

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
	stop     chan struct{}
	dropped  atomic.Uint64
	closed   bool
}

func New(pack *config.Pack, dir string) (*Player, error) {
	p := &Player{sounds: make(map[uint16][]byte), rng: rand.New(rand.NewSource(1)), queue: make(chan []byte, 32), done: make(chan struct{}), stop: make(chan struct{})}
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
	go p.mix()
	return p, nil
}

type voice struct {
	pcm    []byte
	offset int
}

func (p *Player) mix() {
	defer close(p.done)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	voices := make([]voice, 0, 32)
	closed := false
	for {
		select {
		case pcm, ok := <-p.queue:
			if !ok {
				closed = true
			} else {
				if len(voices) >= 32 {
					voices = voices[1:]
					p.dropped.Add(1)
				}
				voices = append(voices, voice{pcm: pcm})
			}
		case <-ticker.C:
		forDrain:
			for {
				select {
				case pcm, ok := <-p.queue:
					if !ok {
						closed = true
						break forDrain
					}
					if len(voices) >= 32 {
						voices = voices[1:]
						p.dropped.Add(1)
					}
					voices = append(voices, voice{pcm: pcm})
				default:
					break forDrain
				}
			}
			mixed := make([]int32, frameBytes/2)
			active := voices[:0]
			for _, v := range voices {
				end := v.offset + frameBytes
				if end > len(v.pcm) {
					end = len(v.pcm)
				}
				for pos := v.offset; pos+1 < end; pos += 2 {
					mixed[(pos-v.offset)/2] += int32(int16(binary.LittleEndian.Uint16(v.pcm[pos : pos+2])))
				}
				v.offset = end
				if v.offset < len(v.pcm) {
					active = append(active, v)
				}
			}
			voices = active
			frame := make([]byte, frameBytes)
			gain := int32(len(voices))
			if gain < 1 {
				gain = 1
			}
			for i, sample := range mixed {
				sample /= gain
				if sample > 32767 {
					sample = 32767
				}
				if sample < -32768 {
					sample = -32768
				}
				binary.LittleEndian.PutUint16(frame[i*2:i*2+2], uint16(int16(sample)))
			}
			if _, err := p.input.Write(frame); err != nil {
				log.Printf("PipeWire stream write failed: %v", err)
				return
			}
			if closed && len(voices) == 0 {
				return
			}
		case <-p.stop:
			return
		}
	}
}

func (p *Player) Play(code uint16) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	pcm := p.sounds[code]
	if len(pcm) == 0 && len(p.defaults) > 0 {
		pcm = p.defaults[p.rng.Intn(len(p.defaults))]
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
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil
		}
		p.closed = true
		close(p.stop)
		p.mu.Unlock()
		<-p.done
		_ = p.input.Close()
	}
	if p.command != nil {
		if p.command.Process != nil {
			_ = p.command.Process.Kill()
		}
		err := p.command.Wait()
		if n := p.dropped.Load(); n > 0 {
			log.Printf("dropped %d sounds because the playback queue was full", n)
		}
		return err
	}
	return nil
}
