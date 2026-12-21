# klick

klick plays key sounds by reading Linux evdev input devices. It does not
call a compositor API, so it works with Wayland compositors that expose the
usual `/dev/input/event*` devices. It is Linux-only and the user must have
permission to read those devices (commonly through the `input` group or a
udev rule).

## Build and run

```sh
go build -o klick ./cmd/klick
./klick
```

On NixOS, add this repository as a flake input and install `inputs.klick.packages.${pkgs.system}.default`, or import `inputs.klick.nixosModules.default` to add it to `environment.systemPackages`. The installed command is `klick`.

Sound packs are shipped with klick under `assets/soundpacks` in this repository
and under `$out/share/klick/soundpacks` in the Nix package. They no longer need
to come from the WayClick config tree. The default user config directory is
`${XDG_CONFIG_HOME:-~/.config}/klick`. Create `settings.json` there to keep
preferences:

```json
{
  "active_pack": "default",
  "enable_trackpads": false
}
```

Each bundled sound pack contains its `config.json` and audio files. Put custom
packs in `~/.config/klick/soundpacks/`; they override bundled packs with the
same name. `.active_pack` selects a pack; `-pack NAME` overrides it. The
existing Quickshell selector's `.config/wayclick/.active_pack` is still read
when no klick selection is set. `-config DIR` changes the user config directory
and `-trackpads` enables touchpad devices.

Audio playback uses `pw-play` (PipeWire) with `paplay` as a fallback (PulseAudio
compatibility). Keep one of those tools installed. Run as your normal user,
never as root.

## Layout

- `cmd/klick`: command line entry point
- `internal/config`: sound pack config parsing
- `internal/input`: Linux evdev discovery and event reading
- `internal/audio`: sound selection and playback
