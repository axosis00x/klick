// package audio provides persistent PipeWire playback for klick.
package audio

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"klick/internal/config"
)

const sampleRate = "48000"
const frameSamples = 240 // five milliseconds at 48 kHz
const frameBytes = frameSamples * 2 * 2
const queueCapacity = 16

// Player keeps one PipeWire playback stream open and pre-decodes pack sounds.
type Player struct {
	sounds    map[uint16][]byte
	defaults  [][]byte
	input     io.WriteCloser
	command   *exec.Cmd
	mu        sync.Mutex
	streamMu  sync.RWMutex
	rng       *rand.Rand
	queue     chan []byte
	done      chan struct{}
	stop      chan struct{}
	closeDone chan struct{}
	dropped   atomic.Uint64
	streamUp  atomic.Bool
	closed    bool
	closeErr  error
}

func New(pack *config.Pack, dir string) (*Player, error) {
	p := &Player{sounds: make(map[uint16][]byte), rng: rand.New(rand.NewSource(1)), queue: make(chan []byte, queueCapacity), done: make(chan struct{}), stop: make(chan struct{}), closeDone: make(chan struct{})}
	cacheRoot, cacheErr := os.UserCacheDir()
	if cacheErr == nil {
		cacheRoot = filepath.Join(cacheRoot, "klick", "audio")
		cacheErr = os.MkdirAll(cacheRoot, 0o700)
	}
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
				var cachePath string
				if cacheErr == nil {
					if info, err := os.Stat(path); err == nil {
						key := fmt.Sprintf("%s:%d:%d", path, info.ModTime().UnixNano(), info.Size())
						cachePath = filepath.Join(cacheRoot, fmt.Sprintf("%x.pcm", sha256.Sum256([]byte(key))))
						if pcm, err := os.ReadFile(cachePath); err == nil && len(pcm) > 0 {
							results <- result{name: name, pcm: pcm}
							continue
						}
					}
				}
				cmd := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "s16le", "-acodec", "pcm_s16le", "-ar", sampleRate, "-ac", "2", "pipe:1")
				pcm, err := cmd.Output()
				if err != nil {
					results <- result{name: name, err: fmt.Errorf("decode %s: %w", name, err)}
					continue
				}
				if cachePath != "" && len(pcm) > 0 {
					tmp := cachePath + ".tmp-" + strconv.Itoa(os.Getpid())
					if os.WriteFile(tmp, pcm, 0o600) == nil {
						_ = os.Rename(tmp, cachePath)
					}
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
	cmd := exec.Command("pw-cat", "--playback", "--raw", "--format", "s16", "--rate", sampleRate, "--channels", "2", "--latency", "5ms", "--properties", "application.name=klick,application.process.binary=klick,media.name=klick keyboard sounds,media.role=Game", "-")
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
	select {
	case <-p.stop:
		return fmt.Errorf("playback stopped")
	default:
	}
	oldInput, oldCmd := p.input, p.command
	if oldCmd != nil && oldCmd.Process != nil {
		_ = oldCmd.Process.Kill()
		_ = oldCmd.Wait()
	}
	if oldInput != nil {
		_ = oldInput.Close()
	}
	p.streamUp.Store(false)
	cmd := exec.Command("pw-cat", "--playback", "--raw", "--format", "s16", "--rate", sampleRate, "--channels", "2", "--latency", "5ms", "--properties", "application.name=klick,application.process.binary=klick,media.name=klick keyboard sounds,media.role=Game", "-")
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
	mixed := make([]int32, frameBytes/2)
	frame := make([]byte, frameBytes)
	closed := false
	restartDelay := 25 * time.Millisecond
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
			voiceCount := len(voices)
			clear(mixed)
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
			gain := int32(voiceCount)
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
				p.streamUp.Store(false)
				// sounds queued while PipeWire was unavailable must not play late.
				voices = voices[:0]
				p.discardQueued()
				log.Printf("PipeWire stream write failed: %v", err)
				if restartErr := p.restartStream(); restartErr != nil {
					log.Printf("PipeWire stream restart failed: %v", restartErr)
				}
				if !p.pause(restartDelay) {
					return
				}
				if restartDelay < time.Second {
					restartDelay *= 2
				}
				continue
			}
			restartDelay = 25 * time.Millisecond
			if closed && len(voices) == 0 {
				return
			}
		case <-p.stop:
			return
		}
	}
}

func (p *Player) discardQueued() {
	for {
		select {
		case <-p.queue:
			p.dropped.Add(1)
		default:
			return
		}
	}
}

func (p *Player) pause(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-p.stop:
		return false
	case <-timer.C:
		return true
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
		// prefer fresh key sounds over queued sounds that would arrive late.
		select {
		case <-p.queue:
			p.dropped.Add(1)
		default:
		}
		select {
		case p.queue <- pcm:
		default:
			p.dropped.Add(1)
		}
	}
}

// available reports whether a PipeWire playback process is currently connected.
func (p *Player) Available() bool { return p.streamUp.Load() }

func (p *Player) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		<-p.closeDone
		return p.closeErr
	}
	p.closed = true
	close(p.stop)
	p.mu.Unlock()

	// killing pw-cat unblocks the mixer's pipe write so shutdown does not wait
	// for PipeWire to drain buffered audio.
	p.streamMu.Lock()
	cmd := p.command
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	p.streamMu.Unlock()
	<-p.done

	p.streamMu.Lock()
	if p.input != nil {
		_ = p.input.Close()
	}
	p.streamMu.Unlock()
	if cmd != nil {
		p.closeErr = cmd.Wait()
		var exitErr *exec.ExitError
		if errors.As(p.closeErr, &exitErr) {
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signal() == syscall.SIGKILL {
				p.closeErr = nil
			}
		}
	}
	if n := p.dropped.Load(); n > 0 {
		log.Printf("dropped %d sounds because playback was unavailable or the queue was full", n)
	}
	close(p.closeDone)
	return p.closeErr
}
