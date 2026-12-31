# changelog

## Unreleased

- play the intended sounds for arrow, navigation, right-hand modifier and keypad keys.
- stop polling input devices 100 times a second each.
- back off when PipeWire is unavailable instead of respawning `pw-cat` rapidly.
- key the decoded sound cache by content and remove entries unused for 30 days.
- find bundled packs when run outside the repository.
- reject unknown names in `--pack`, and keep `--trackpads` with `--pack` and `--toggle`.
- ignore control commands from other users.

## 0.0.1

- add the Go `klick` keyboard sound engine with Linux evdev input monitoring.
- bundle sound packs and support user configuration and pack selection.
- add Nix flake packaging and Quickshell integration.
