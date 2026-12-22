// package input reads linux evdev event devices, independent of compositor.
package input

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

type Device struct{ Path, Name string }

func Discover(trackpads bool) ([]Device, error) {
	paths, err := filepath.Glob("/dev/input/event*")
	if err != nil {
		return nil, err
	}
	var out []Device
	for _, path := range paths {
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

func (d Device) Listen(ctx context.Context, key func(uint16)) error {
	fd, err := syscall.Open(d.Path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	// linux input_event is 24 bytes on 64-bit systems (timeval + type/code/value).
	buf := make([]byte, 24)
	for {
		if ctx.Err() != nil {
			return nil
		}
		poll := struct {
			fd      int32
			events  int16
			revents int16
		}{fd: int32(fd), events: 1}
		_, _, errno := syscall.Syscall(syscall.SYS_POLL, uintptr(unsafe.Pointer(&poll)), 1, 10)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return errno
		}
		if poll.revents == 0 {
			continue
		}
		n, err := syscall.Read(fd, buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				continue
			}
			return err
		}
		if n != len(buf) {
			return fmt.Errorf("short evdev event: %d bytes", n)
		}
		if binary.LittleEndian.Uint16(buf[16:18]) == 1 && binary.LittleEndian.Uint32(buf[20:24]) == 1 {
			key(binary.LittleEndian.Uint16(buf[18:20]))
		}
	}
}
