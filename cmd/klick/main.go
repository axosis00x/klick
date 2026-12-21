package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"klick/internal/audio"
	"klick/internal/config"
	"klick/internal/input"
)

func main() {
	home := os.Getenv("HOME")
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	defaultConfig := filepath.Join(configHome, "klick")
	configDir := flag.String("config", defaultConfig, "klick config directory")
	pack := flag.String("pack", "", "sound pack name (defaults to .active_pack or default)")
	toggle := flag.Bool("toggle", false, "toggle the background listener")
	trackpads := flag.Bool("trackpads", false, "include touchpad and trackpad devices")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintln(out, "klick - keyboard sound effects for Linux desktops\n")
		fmt.Fprintln(out, "Usage:\n  klick [options]\n\nOptions:")
		flag.PrintDefaults()
		fmt.Fprintln(out, "\nConfiguration:")
		fmt.Fprintln(out, "  settings.json                         Optional preferences in the config directory")
		fmt.Fprintln(out, "  .active_pack                          Selected pack when --pack is omitted")
		fmt.Fprintln(out, "  soundpacks/<name>/config.json + WAVs  Sound pack files")
		fmt.Fprintln(out, "\nExamples:")
		fmt.Fprintln(out, "  klick")
		fmt.Fprintln(out, "  klick --pack animal_crossing_nl")
		fmt.Fprintln(out, "  klick --toggle")
		fmt.Fprintln(out, "  klick --config ~/.config/klick")
		fmt.Fprintln(out, "\nAudio requires pw-play or paplay. Input access requires permission to read /dev/input.")
	}
	flag.Parse()

	if os.Geteuid() == 0 {
		log.Fatal("do not run klick as root")
	}
	pidFile := filepath.Join(*configDir, "klick.pid")
	if *toggle || *pack != "" {
		if *pack != "" {
			if *pack == "." || *pack == ".." || strings.ContainsAny(*pack, `/\\`) {
				log.Fatalf("invalid pack name %q", *pack)
			}
			if err := os.MkdirAll(*configDir, 0o755); err != nil {
				log.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*configDir, ".active_pack"), []byte(*pack), 0o644); err != nil {
				log.Fatal(err)
			}
		}
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && syscall.Kill(pid, 0) == nil {
				_ = syscall.Kill(pid, syscall.SIGTERM)
				if *toggle {
					return
				}
				for i := 0; i < 30 && syscall.Kill(pid, 0) == nil; i++ {
					time.Sleep(100 * time.Millisecond)
				}
			}
		}
		exe, err := os.Executable()
		if err != nil {
			log.Fatal(err)
		}
		cmd := exec.Command(exe, "--config", *configDir)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			log.Fatal(err)
		}
		return
	}
	_ = os.MkdirAll(*configDir, 0o755)
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644)
	defer os.Remove(pidFile)
	settings, err := config.LoadSettings(filepath.Join(*configDir, "settings.json"))
	if err != nil {
		log.Fatal(err)
	}
	name := strings.TrimSpace(*pack)
	if name == "" {
		name = settings.ActivePack
	}
	if name == "" {
		b, _ := os.ReadFile(filepath.Join(*configDir, ".active_pack"))
		name = strings.TrimSpace(string(b))
	}
	if !*trackpads {
		*trackpads = settings.EnableTrackpads
	}
	if name == "" {
		name = "default"
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		log.Fatalf("invalid pack name %q", name)
	}
	packRoot := os.Getenv("KLICK_DATA_DIR")
	if packRoot == "" {
		packRoot = filepath.Join("assets", "soundpacks")
	}
	// User-installed packs override built-in packs with the same name.
	userPackRoot := filepath.Join(*configDir, "soundpacks")
	if _, err := os.Stat(filepath.Join(userPackRoot, name, "config.json")); err == nil {
		packRoot = userPackRoot
	}
	assetDir := filepath.Join(packRoot, name)
	if _, err := os.Stat(filepath.Join(assetDir, "config.json")); err != nil && name != "default" {
		log.Printf("pack %q unavailable; using default", name)
		assetDir = filepath.Join(packRoot, "default")
	}
	cfg, err := config.Load(assetDir)
	if err != nil {
		log.Fatal(err)
	}
	player, err := audio.New(cfg, assetDir)
	if err != nil {
		log.Fatal(err)
	}
	defer player.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("klick started (pack %s); watching Linux input devices", filepath.Base(assetDir))
	active := make(map[string]bool)
	var activeMu sync.Mutex
	for ctx.Err() == nil {
		devices, err := input.Discover(*trackpads)
		if err != nil {
			log.Printf("device scan: %v", err)
		}
		for _, d := range devices {
			activeMu.Lock()
			if active[d.Path] {
				activeMu.Unlock()
				continue
			}
			active[d.Path] = true
			activeMu.Unlock()
			log.Printf("connected: %s (%s)", d.Name, d.Path)
			go func(d input.Device) {
				if err := d.Listen(ctx, func(code uint16) { player.Play(code) }); err != nil && ctx.Err() == nil {
					log.Printf("%s: %v", d.Path, err)
				}
				activeMu.Lock()
				delete(active, d.Path)
				activeMu.Unlock()
			}(d)
		}
		time.Sleep(3 * time.Second)
		// Device workers exit when their file descriptor closes; rescanning handles hotplug.
	}
	fmt.Println("klick stopped")
}
