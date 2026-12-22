// package audio provides persistent PipeWire playback for klick.
package audio

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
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
	streamMu sync.RWMutex
	rng      *rand.Rand
	queue    chan []byte
	done     chan struct{}
	stop     chan struct{}
	dropped  atomic.Uint64
	streamUp atomic.Bool
	closed   bool
}

func New(pack *config.Pack, dir string) (*Player, error) {
	p := &Player{sounds: make(map[uint16][]byte), rng: rand.New(rand.NewSource(1)), queue: make(chan []byte, 32), done: make(chan struct{}), stop: make(chan struct{})}
	names := make(map[string]bool)
	for _, name := range pack.Defaults {
		names[name] = true
	}
	for _, name := range pack.Mappings {
		names[name] = true
	}
	type result struct {
		name string
		pcm  []byte
		err  error
	}
	jobs := make(chan string)
	results := make(chan result, len(names))
	workers := 8
	if len(names) < workers {
		workers = len(names)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range jobs {
				path := filepath.Join(dir, name)
				cmd := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "s16le", "-acodec", "pcm_s16le", "-ar", sampleRate, "-ac", "2", "pipe:1")
				pcm, err := cmd.Output()
				if err != nil {
					results <- result{name: name, err: fmt.Errorf("decode %s: %w", name, err)}
					continue
				}
				results <- result{name: name, pcm: pcm}
			}
		}()
	}
	go func() {
		for name := range names {
			jobs <- name
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	cache := make(map[string][]byte, len(names))
	for item := range results {
		if item.err != nil {
			log.Printf("sound %q skipped: %v", item.name, item.err)
		} else {
			cache[item.name] = item.pcm
		}
	}
	for _, name := range pack.Defaults {
		pcm := cache[name]
		if len(pcm) == 0 {
			continue
		}
		p.defaults = append(p.defaults, pcm)
	}
	for code, name := range pack.Mappings {
		pcm := cache[name]
		if len(pcm) == 0 {
			continue
		}
		p.sounds[code] = pcm
	}
	if len(p.sounds) == 0 && len(p.defaults) == 0 {
		return nil, fmt.Errorf("sound pack contains no decodable sounds")
	}
	if err := p.startStream(); err != nil {
		return nil, err
	}
	go p.mix()
	return p, nil
}

func (p *Player) startStream() error {
	cmd := exec.Command("pw-cat", "--playback", "--raw", "--format", "s16", "--rate", sampleRate, "--channels", "2", "--latency", "10ms", "--properties", "application.name=klick,application.process.binary=klick,media.name=klick keyboard sounds,media.role=Game", "-")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start PipeWire playback stream: %w", err)
	}
	p.streamMu.Lock()
	p.input, p.command = stdin, cmd
	p.streamMu.Unlock()
	p.streamUp.Store(true)
	return nil
}

func (p *Player) restartStream() error {
	select {
	case <-p.stop:
		return fmt.Errorf("playback stopped")
	default:
	}
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	oldInput, oldCmd := p.input, p.command
	if oldCmd != nil && oldCmd.Process != nil {
		_ = oldCmd.Process.Kill()
		_ = oldCmd.Wait()
	}
	if oldInput != nil {
		_ = oldInput.Close()
	}
	p.streamUp.Store(false)
	cmd := exec.Command("pw-cat", "--playback", "--raw", "--format", "s16", "--rate", sampleRate, "--channels", "2", "--latency", "10ms", "--properties", "application.name=klick,application.process.binary=klick,media.name=klick keyboard sounds,media.role=Game", "-")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("restart PipeWire playback stream: %w", err)
	}
	p.input, p.command = stdin, cmd
	p.streamUp.Store(true)
	return nil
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
			p.streamMu.RLock()
			stream := p.input
			p.streamMu.RUnlock()
			if _, err := stream.Write(frame); err != nil {
				select {
				case <-p.stop:
					return
				default:
				}
				log.Printf("PipeWire stream write failed: %v", err)
				if restartErr := p.restartStream(); restartErr != nil {
					p.streamUp.Store(false)
					log.Printf("PipeWire stream restart failed: %v", restartErr)
					select {
					case <-p.stop:
						return
					case <-time.After(250 * time.Millisecond):
					}
				}
				continue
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
		p.streamMu.Lock()
		if p.command != nil && p.command.Process != nil {
			_ = p.command.Process.Kill()
		}
		p.streamMu.Unlock()
		<-p.done
		p.streamMu.Lock()
		if p.input != nil {
			_ = p.input.Close()
		}
		p.streamMu.Unlock()
	}
	if p.command != nil {
		p.streamMu.Lock()
		cmd := p.command
		p.streamMu.Unlock()
		var err error
		if cmd != nil {
			err = cmd.Wait()
		}
		if n := p.dropped.Load(); n > 0 {
			log.Printf("dropped %d sounds because the playback queue was full", n)
		}
		return err
	}
	return nil
}
