// package input reads linux evdev event devices, independent of compositor.
package input

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

type Device struct{ Path, Name string }

func Discover(trackpads bool, skip func(path string) bool) ([]Device, error) {
	paths, err := filepath.Glob("/dev/input/event*")
	if err != nil {
		return nil, err
	}
	var out []Device
	for _, path := range paths {
		if skip(path) {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(readName(f))
		keyCapable := hasKeyEvents(f)
		_ = f.Close()
		if name == "" || !keyCapable {
			continue
		}
		low := strings.ToLower(name)
		if !trackpads && (strings.Contains(low, "touchpad") || strings.Contains(low, "trackpad")) {
			continue
		}
		out = append(out, Device{Path: path, Name: name})
	}
	return out, nil
}

func hasKeyEvents(f *os.File) bool {
	bits := make([]byte, 96)
	request := uintptr(0x80004521 | (len(bits) << 16))
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(unsafe.Pointer(&bits[0])))
	if errno != 0 {
		return false
	}
	keyboardKeys := hasBit(bits, 30) && hasBit(bits, 44) && hasBit(bits, 57)
	mouseButtons := hasBit(bits, 272) || hasBit(bits, 273) || hasBit(bits, 274)
	return keyboardKeys || mouseButtons
}

func hasBit(bits []byte, code int) bool {
	return code/8 < len(bits) && bits[code/8]&(1<<uint(code%8)) != 0
}

func readName(f *os.File) string {
	// evioCGName uses _IOC_READ | (length << 16) | ('E' << 8) | 0x06.
	buf := make([]byte, 256)
	request := uintptr(0x80004506 | (len(buf) << 16))
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

// sizeof(struct input_event) on 64-bit systems
const eventSize = 24

func (d Device) Listen(ctx context.Context, key func(uint16)) error {
	f, err := os.OpenFile(d.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// Closing the file unblocks a pending Read.
	defer context.AfterFunc(ctx, func() { _ = f.Close() })()
	buf := make([]byte, 64*eventSize)
	for {
		n, err := f.Read(buf)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		if n%eventSize != 0 {
			return fmt.Errorf("short evdev event: %d bytes", n)
		}
		pressedKeys(buf[:n], key)
	}
}

func pressedKeys(events []byte, key func(uint16)) {
	for ; len(events) >= eventSize; events = events[eventSize:] {
		if binary.LittleEndian.Uint16(events[16:]) == 1 && binary.LittleEndian.Uint32(events[20:]) == 1 {
			key(binary.LittleEndian.Uint16(events[18:]))
		}
	}
}
