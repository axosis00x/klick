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
	"sort"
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
	pack := flag.String("pack", "", "select a sound pack and restart the listener")
	toggle := flag.Bool("toggle", false, "toggle the background listener")
	showPack := flag.Bool("show-pack", false, "print the selected sound pack")
	listPacks := flag.Bool("list-packs", false, "print available sound packs")
	trackpads := flag.Bool("trackpads", false, "include touchpad and trackpad devices")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintln(out, "klick - keyboard sound effects for Linux desktops\n")
		fmt.Fprintln(out, "Usage:\n  klick [options]\n\nOptions:")
		flag.PrintDefaults()
		fmt.Fprintln(out, "\nConfiguration:")
		fmt.Fprintln(out, "  settings.json                         Optional preferences in the config directory")
		fmt.Fprintln(out, "  active_pack and enable_trackpads in settings.json")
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
	settingsPath := filepath.Join(*configDir, "settings.json")
	settings, err := config.LoadSettings(settingsPath)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := os.Stat(settingsPath); os.IsNotExist(err) {
		if err := config.SaveSettings(settingsPath, settings); err != nil {
			log.Fatal(err)
		}
	}
	if *listPacks {
		root := os.Getenv("KLICK_DATA_DIR")
		if root == "" {
			root = filepath.Join("assets", "soundpacks")
		}
		names := map[string]bool{"default": true}
		for _, dir := range []string{root, filepath.Join(*configDir, "soundpacks")} {
			entries, _ := os.ReadDir(dir)
			for _, entry := range entries {
				if entry.IsDir() {
					if _, err := os.Stat(filepath.Join(dir, entry.Name(), "config.json")); err == nil {
						names[entry.Name()] = true
					}
				}
			}
		}
		var ordered []string
		for name := range names {
			ordered = append(ordered, name)
		}
		sort.Strings(ordered)
		fmt.Println(strings.Join(ordered, "\n"))
		return
	}
	if *showPack {
		name := settings.ActivePack
		if name == "" {
			name = "default"
		}
		fmt.Println(name)
		return
	}
	if *toggle || *pack != "" {
		if *pack != "" {
			if *pack == "." || *pack == ".." || strings.ContainsAny(*pack, `/\\`) {
				log.Fatalf("invalid pack name %q", *pack)
			}
			settings.ActivePack = *pack
			if err := config.SaveSettings(settingsPath, settings); err != nil {
				log.Fatal(err)
			}
		}
		pid := findKlickProcess()
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			if *toggle {
				return
			}
			for i := 0; i < 30 && syscall.Kill(pid, 0) == nil; i++ {
				time.Sleep(100 * time.Millisecond)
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
	name := strings.TrimSpace(*pack)
	if name == "" {
		name = settings.ActivePack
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

func findKlickProcess() int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		name, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
		if err == nil && strings.TrimSpace(string(name)) == "klick" {
			return pid
		}
	}
	return 0
}
