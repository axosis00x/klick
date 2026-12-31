// Package audio provides persistent, low-latency PipeWire playback for klick.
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
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"klick/internal/config"
)

const (
	sampleRate    = "48000"
	frameSamples  = 240
	frameBytes    = frameSamples * 2 * 2
	queueCapacity = 16
	maxVoices     = 32
	// The kernel pipe to pw-cat defaults to 64 KiB, about 340 ms of audio.
	// One page is about 21 ms, so sounds cannot pile up in front of pw-cat.
	pipeBytes   = 4096
	fSetPipeSz  = 1031
	maxSoundAge = 100 * time.Millisecond

	minRestartDelay = 25 * time.Millisecond
	maxRestartDelay = 5 * time.Second
	// The pipe accepts a few frames even if pw-cat is about to exit, so only a
	// stream that has lasted this long counts as healthy.
	healthyStream = 5 * time.Second
	cacheMaxAge = 30 * 24 * time.Hour
)

type request struct {
	pcm []byte
	at  time.Time
}

type Player struct {
	sounds   map[uint16][]byte
	defaults [][]byte

	mu     sync.Mutex
	rng    *rand.Rand
	closed bool

	streamMu sync.Mutex
	input    *os.File
	command  *exec.Cmd

	queue    chan request
	stop     chan struct{}
	done     chan struct{}
	dropped  atomic.Uint64
	streamUp atomic.Bool
}

func New(pack *config.Pack, dir string) (*Player, error) {
	p := &Player{
		sounds: make(map[uint16][]byte),
		rng:    rand.New(rand.NewSource(time.Now().UnixNano())),
		queue:  make(chan request, queueCapacity),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	cache := decodeAll(pack, dir)
	for _, name := range pack.Defaults {
		if pcm := cache[name]; len(pcm) > 0 {
			p.defaults = append(p.defaults, pcm)
		}
	}
	for code, name := range pack.Mappings {
		if pcm := cache[name]; len(pcm) > 0 {
			p.sounds[code] = pcm
		}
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

func decodeAll(pack *config.Pack, dir string) map[string][]byte {
	cacheRoot, cacheErr := os.UserCacheDir()
	if cacheErr == nil {
		cacheRoot = filepath.Join(cacheRoot, "klick", "audio")
		cacheErr = os.MkdirAll(cacheRoot, 0o700)
	}
	if cacheErr != nil {
		cacheRoot = ""
	}
	names := make(map[string]bool)
	for _, name := range pack.Defaults {
		names[name] = true
	}
	for _, name := range pack.Mappings {
		names[name] = true
	}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		out   = make(map[string][]byte, len(names))
		slots = make(chan struct{}, 8)
	)
	for name := range names {
		wg.Add(1)
		slots <- struct{}{}
		go func(name string) {
			defer wg.Done()
			defer func() { <-slots }()
			pcm, err := decode(filepath.Join(dir, name), cacheRoot)
			if err != nil {
				log.Printf("sound %q skipped: %v", name, err)
				return
			}
			pcm = trimLeadingSilence(pcm)
			mu.Lock()
			out[name] = pcm
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	if cacheRoot != "" {
		pruneCache(cacheRoot, time.Now().Add(-cacheMaxAge))
	}
	return out
}

// The cache is keyed by content because every Nix rebuild changes the path.
func decode(path, cacheRoot string) ([]byte, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cachePath string
	if cacheRoot != "" {
		cachePath = filepath.Join(cacheRoot, fmt.Sprintf("%x.pcm", sha256.Sum256(source)))
		if pcm, err := os.ReadFile(cachePath); err == nil && len(pcm) > 0 {
			now := time.Now()
			_ = os.Chtimes(cachePath, now, now)
			return pcm, nil
		}
	}
	pcm, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "s16le",
		"-acodec", "pcm_s16le", "-ar", sampleRate, "-ac", "2", "pipe:1").Output()
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if cachePath != "" && len(pcm) > 0 {
		writeCache(cachePath, pcm)
	}
	return pcm, nil
}

func writeCache(path string, pcm []byte) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return
	}
	_, err = tmp.Write(pcm)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
}

func pruneCache(root string, cutoff time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.Contains(entry.Name(), ".pcm") {
			continue
		}
		if info, err := entry.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(root, entry.Name()))
		}
	}
}

func trimLeadingSilence(pcm []byte) []byte {
	level := func(i int) int {
		v := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
		if v < 0 {
			return -v
		}
		return v
	}
	peak := 0
	for i := 0; i+1 < len(pcm); i += 2 {
		peak = max(peak, level(i))
	}
	if peak == 0 {
		return pcm
	}
	for i := 0; i+1 < len(pcm); i += 2 {
		if level(i) > peak/50 {
			start := max(0, i/4-48) * 4
			return pcm[start:]
		}
	}
	return pcm
}

func (p *Player) startStream() error {
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	select {
	case <-p.stop:
		return errors.New("playback stopped")
	default:
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := setPipeSize(w, pipeBytes); err != nil {
		w.Close()
		return fmt.Errorf("shrink audio pipe: %w", err)
	}
	cmd := exec.Command("pw-cat", "--playback", "--raw", "--format", "s16",
		"--rate", sampleRate, "--channels", "2", "--latency", "10ms",
		"--properties", "application.name=klick,application.process.binary=klick,media.name=klick keyboard sounds,media.role=Game", "-")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = r, io.Discard, os.Stderr
	if err := cmd.Start(); err != nil {
		w.Close()
		return fmt.Errorf("start PipeWire playback stream: %w", err)
	}
	p.input, p.command = w, cmd
	p.streamUp.Store(true)
	return nil
}

func setPipeSize(f *os.File, size int) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, fSetPipeSz, uintptr(size))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func (p *Player) reapStream() {
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	p.streamUp.Store(false)
	if p.command == nil {
		return
	}
	_ = p.command.Process.Kill()
	_ = p.command.Wait()
	_ = p.input.Close()
	p.command = nil
}

// mix has no timer: each write blocks until pw-cat has room, so the sound
// card's clock paces the loop and the two clocks cannot drift apart.
func (p *Player) mix() {
	defer close(p.done)
	voices := make([][]byte, 0, maxVoices)
	mixed := make([]int32, frameBytes/2)
	frame := make([]byte, frameBytes)
	restartDelay := minRestartDelay
	streamStart := time.Now()
	for {
		select {
		case <-p.stop:
			return
		default:
		}

	drain:
		for {
			select {
			case req := <-p.queue:
				if time.Since(req.at) > maxSoundAge {
					p.dropped.Add(1)
					continue
				}
				if len(voices) == maxVoices {
					copy(voices, voices[1:])
					voices = voices[:maxVoices-1]
					p.dropped.Add(1)
				}
				voices = append(voices, req.pcm)
			default:
				break drain
			}
		}

		clear(mixed)
		active := voices[:0]
		for _, pcm := range voices {
			n := min(len(pcm), frameBytes)
			for i := 0; i+1 < n; i += 2 {
				mixed[i/2] += int32(int16(binary.LittleEndian.Uint16(pcm[i:])))
			}
			if n < len(pcm) {
				active = append(active, pcm[n:])
			}
		}
		voices = active

		for i, s := range mixed {
			s = max(-32768, min(32767, s))
			binary.LittleEndian.PutUint16(frame[i*2:], uint16(int16(s)))
		}

		if _, err := p.input.Write(frame); err != nil {
			select {
			case <-p.stop:
				return
			default:
			}
			log.Printf("PipeWire stream write failed: %v", err)
			voices = voices[:0]
			p.reapStream()
			if time.Since(streamStart) >= healthyStream {
				restartDelay = minRestartDelay
			}
			select {
			case <-p.stop:
				return
			case <-time.After(restartDelay):
			}
			restartDelay = min(2*restartDelay, maxRestartDelay)
			if err := p.startStream(); err != nil {
				log.Printf("PipeWire stream restart failed: %v", err)
			}
			streamStart = time.Now()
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
	req := request{pcm: pcm, at: time.Now()}
	select {
	case p.queue <- req:
		return
	default:
	}
	select {
	case <-p.queue:
		p.dropped.Add(1)
	default:
	}
	select {
	case p.queue <- req:
	default:
		p.dropped.Add(1)
	}
}

func (p *Player) Available() bool { return p.streamUp.Load() }

func (p *Player) Close() error {
	p.mu.Lock()
	first := !p.closed
	p.closed = true
	if first {
		close(p.stop)
	}
	p.mu.Unlock()

	p.streamMu.Lock()
	if p.command != nil {
		_ = p.command.Process.Kill()
	}
	p.streamMu.Unlock()
	<-p.done
	p.reapStream()
	if first {
		if n := p.dropped.Load(); n > 0 {
			log.Printf("dropped %d late or overflowing sounds", n)
		}
	}
	return nil
}
