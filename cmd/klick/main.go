package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	resume := flag.Bool("resume", false, "internal: start after the previous listener exits")
	status := flag.Bool("status", false, "show listener and selected pack status")
	checkConfig := flag.Bool("check-config", false, "validate the selected sound pack and audio tools")
	trackpads := flag.Bool("trackpads", false, "include touchpad and trackpad devices")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprint(out, "klick - keyboard sound effects for Linux desktops\n\n")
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
		fmt.Fprintln(out, "\nAudio uses a persistent PipeWire stream and ffmpeg to load sounds. Input access requires permission to read /dev/input.")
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
	if *listPacks {
		names := map[string]bool{}
		for _, dir := range []string{bundledPackRoot(), filepath.Join(*configDir, "soundpacks")} {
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
	if *status {
		state, err := sendControl("ping", *configDir)
		if err != nil {
			state = "stopped"
		}
		audioState := "unavailable"
		if state != "stopped" {
			if result, err := sendControl("audio", *configDir); err == nil {
				audioState = result
			} else {
				audioState = "starting"
			}
		}
		fmt.Printf("listener: %s\naudio: %s\npack: %s\n", state, audioState, selectedPack(settings.ActivePack))
		return
	}
	if *checkConfig {
		name := selectedPack(settings.ActivePack)
		dir, ok := findPack(*configDir, name)
		if !validPackName(name) || !ok {
			log.Fatalf("sound pack %q not found", name)
		}
		pack, err := config.Load(dir)
		if err != nil {
			log.Fatal(err)
		}
		problems := 0
		seen := map[string]bool{}
		for _, file := range pack.Defaults {
			seen[file] = true
		}
		for _, file := range pack.Mappings {
			seen[file] = true
		}
		for file := range seen {
			if !fileExists(filepath.Join(dir, file)) {
				fmt.Printf("missing sound: %s\n", file)
				problems++
			}
		}
		for _, tool := range []string{"ffmpeg", "pw-cat"} {
			if _, err := exec.LookPath(tool); err != nil {
				fmt.Printf("missing required command: %s\n", tool)
				problems++
			}
		}
		if problems > 0 {
			os.Exit(1)
		}
		fmt.Printf("configuration ok: pack %s (%d sound files)\n", name, len(seen))
		return
	}
	if *resume {
		guard, err := net.Listen("unix", resumeSocket(*configDir))
		if err != nil {
			return
		}
		defer guard.Close()
		waitForListenerStop(*configDir)
		launchListener(*configDir, false, *trackpads)
		return
	}
	if *toggle || *pack != "" {
		if *pack != "" {
			if !validPackName(*pack) {
				log.Fatalf("invalid pack name %q", *pack)
			}
			if _, ok := findPack(*configDir, *pack); !ok {
				log.Fatalf("sound pack %q not found; run `klick --list-packs` to see the available packs", *pack)
			}
			settings.ActivePack = *pack
			if err := config.SaveSettings(settingsPath, settings); err != nil {
				log.Fatal(err)
			}
		}
		if *toggle {
			state, err := sendControl("ping", *configDir)
			if err == nil && state != "stopping" {
				_, _ = sendControl("stop", *configDir)
				return
			}
			if err == nil && state == "stopping" {
				launchListener(*configDir, true, *trackpads)
				return
			}
		} else if _, err := sendControl("stop", *configDir); err == nil {
			waitForListenerStop(*configDir)
		}
		launchListener(*configDir, false, *trackpads)
		for i := 0; i < 3000; i++ {
			if response, err := sendControl("ping", *configDir); err == nil && (response == "running" || (*toggle && response == "starting")) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		log.Fatal("klick listener failed to start; run `klick` in a terminal to see the error")
	}
	control, err := net.Listen("unix", controlSocket(*configDir))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "address already in use") {
			log.Printf("klick is already running")
			return
		}
		log.Fatalf("open klick control socket: %v", err)
	}
	defer control.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var ready atomic.Bool
	var playerRef atomic.Pointer[audio.Player]
	go func() {
		for {
			conn, err := control.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				// Abstract sockets have no file permissions.
				if !sameUser(c) {
					return
				}
				_ = c.SetDeadline(time.Now().Add(time.Second))
				command, _ := bufio.NewReader(c).ReadString('\n')
				switch strings.TrimSpace(command) {
				case "ping":
					if ctx.Err() != nil {
						_, _ = fmt.Fprintln(c, "stopping")
					} else if ready.Load() {
						_, _ = fmt.Fprintln(c, "running")
					} else {
						_, _ = fmt.Fprintln(c, "starting")
					}
				case "audio":
					player := playerRef.Load()
					if player == nil {
						_, _ = fmt.Fprintln(c, "starting")
					} else if player.Available() {
						_, _ = fmt.Fprintln(c, "available")
					} else {
						_, _ = fmt.Fprintln(c, "recovering")
					}
				case "stop":
					_, _ = fmt.Fprintln(c, "stopping")
					stop()
				}
			}(conn)
		}
	}()
	name := selectedPack(settings.ActivePack)
	if !*trackpads {
		*trackpads = settings.EnableTrackpads
	}
	if !validPackName(name) {
		log.Fatalf("invalid pack name %q", name)
	}
	assetDir, ok := findPack(*configDir, name)
	if !ok && name != "default" {
		log.Printf("pack %q unavailable; using default", name)
		assetDir, ok = findPack(*configDir, "default")
	}
	if !ok {
		log.Fatal("no sound packs found; set KLICK_DATA_DIR to the soundpacks directory")
	}
	if _, err := os.Stat(settingsPath); os.IsNotExist(err) {
		if err := config.SaveSettings(settingsPath, settings); err != nil {
			log.Printf("could not create settings file: %v", err)
		}
	}
	cfg, err := config.Load(assetDir)
	if err != nil {
		log.Fatal(err)
	}
	player, err := audio.New(cfg, assetDir)
	if err != nil {
		log.Fatal(err)
	}
	playerRef.Store(player)
	defer player.Close()
	if ctx.Err() != nil {
		_ = player.Close()
		return
	}
	ready.Store(true)
	log.Printf("klick started (pack %s); watching Linux input devices", filepath.Base(assetDir))
	active := make(map[string]bool)
	var activeMu sync.Mutex
	var workers sync.WaitGroup
	for ctx.Err() == nil {
		devices, err := input.Discover(*trackpads, func(path string) bool {
			activeMu.Lock()
			defer activeMu.Unlock()
			return active[path]
		})
		if err != nil {
			log.Printf("device scan: %v", err)
		}
		for _, d := range devices {
			activeMu.Lock()
			active[d.Path] = true
			activeMu.Unlock()
			workers.Add(1)
			log.Printf("connected: %s (%s)", d.Name, d.Path)
			go func(d input.Device) {
				defer workers.Done()
				if err := d.Listen(ctx, func(code uint16) { player.Play(code) }); err != nil && ctx.Err() == nil {
					log.Printf("%s: %v", d.Path, err)
				}
				activeMu.Lock()
				delete(active, d.Path)
				activeMu.Unlock()
			}(d)
		}
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	workers.Wait()
	_ = player.Close()
	_ = control.Close()
	fmt.Println("klick stopped")
}

func controlSocket(configDir string) string {
	abs, err := filepath.Abs(configDir)
	if err != nil {
		abs = configDir
	}
	hash := sha256.Sum256([]byte(abs))
	return "@klick-" + fmt.Sprint(os.Getuid()) + "-" + fmt.Sprintf("%x", hash[:8])
}

func sendControl(command, configDir string) (string, error) {
	conn, err := net.DialTimeout("unix", controlSocket(configDir), 100*time.Millisecond)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(300 * time.Millisecond))
	_, err = fmt.Fprintln(conn, command)
	if err != nil {
		return "", err
	}
	if command == "ping" || command == "stop" || command == "audio" {
		response, err := bufio.NewReader(conn).ReadString('\n')
		return strings.TrimSpace(response), err
	}
	return "", nil
}

func launchListener(configDir string, wait, trackpads bool) {
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	args := []string{"--config", configDir}
	if wait {
		args = append(args, "--resume")
	}
	if trackpads {
		args = append(args, "--trackpads")
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		log.Fatal(err)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devNull, devNull, devNull
	if err := cmd.Start(); err != nil {
		log.Fatal(err)
	}
	_ = devNull.Close()
}

func resumeSocket(configDir string) string {
	return controlSocket(configDir) + "-resume"
}

func waitForListenerStop(configDir string) {
	for {
		if _, err := sendControl("ping", configDir); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sameUser(c net.Conn) bool {
	unixConn, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil {
		return false
	}
	return int(cred.Uid) == os.Getuid()
}

func bundledPackRoot() string {
	if root := os.Getenv("KLICK_DATA_DIR"); root != "" {
		return root
	}
	local := filepath.Join("assets", "soundpacks")
	candidates := []string{local}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, local),
			filepath.Join(dir, "..", "share", "klick", "soundpacks"))
	}
	for _, dir := range candidates {
		if fileExists(filepath.Join(dir, "default", "config.json")) {
			return dir
		}
	}
	return local
}

// User-installed packs override bundled packs with the same name.
func findPack(configDir, name string) (string, bool) {
	for _, root := range []string{filepath.Join(configDir, "soundpacks"), bundledPackRoot()} {
		dir := filepath.Join(root, name)
		if fileExists(filepath.Join(dir, "config.json")) {
			return dir, true
		}
	}
	return "", false
}

func validPackName(name string) bool {
	return name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

func selectedPack(name string) string {
	if name == "" {
		return "default"
	}
	return name
}
func fileExists(path string) bool { info, err := os.Stat(path); return err == nil && !info.IsDir() }
