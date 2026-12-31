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
and under `$out/share/klick/soundpacks` in the Nix package. The default user config directory is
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
same name. `settings.json` stores `active_pack` and `enable_trackpads`.
`klick --pack NAME` changes the selected pack and restarts the listener.
`-config DIR` changes the user config directory and `-trackpads` enables
touchpad devices.

Mappings use Linux evdev key codes. Mechvibes codes for the arrow, navigation,
right-hand modifier and keypad keys are translated automatically.

Bundled packs are looked up in `$KLICK_DATA_DIR`, then `assets/soundpacks` in
the current directory or beside the executable, then `../share/klick/soundpacks`
relative to the executable. Decoded audio is cached in
`${XDG_CACHE_HOME:-~/.cache}/klick/audio`; it is safe to delete, and entries
unused for 30 days are removed automatically.

Audio uses one persistent PipeWire stream (`pw-cat`) and `ffmpeg` to decode the
sound pack before playback. The stream appears as `klick` in volume mixers such
as `pavucontrol`. Run as your normal user, never as root.

Use `klick --status` to check the listener and selected pack, and
`klick --check-config` to verify the selected pack's files and required audio
commands. To let a user read input devices on NixOS, add the account to the
`input` group and log out and back in. A device-specific udev rule can be used
instead when broad input-group access is not desired.

The hotkey can be pressed repeatedly without creating more listeners: Klick
uses a per-user abstract Unix socket for single-instance control and does not
write a PID file.

## Layout

- `cmd/klick`: command line entry point
- `internal/config`: sound pack config parsing
- `internal/input`: Linux evdev discovery and event reading
- `internal/audio`: sound selection and playback
