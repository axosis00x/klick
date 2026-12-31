package input

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func event(kind, code uint16, value uint32) []byte {
	b := make([]byte, eventSize)
	binary.LittleEndian.PutUint16(b[16:], kind)
	binary.LittleEndian.PutUint16(b[18:], code)
	binary.LittleEndian.PutUint32(b[20:], value)
	return b
}

func TestPressedKeysIgnoresReleaseRepeatAndSync(t *testing.T) {
	events := slices.Concat(event(1, 30, 1), event(0, 0, 0), event(1, 30, 2), event(1, 30, 0), event(1, 31, 1))
	var got []uint16
	pressedKeys(events, func(code uint16) { got = append(got, code) })
	if want := []uint16{30, 31}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A FIFO stands in for an idle device.
func TestListenReadsAndStopsOnCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "event0")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	keys, done := make(chan uint16, 1), make(chan error, 1)
	go func() { done <- Device{Path: path}.Listen(ctx, func(code uint16) { keys <- code }) }()
	if _, err := syscall.Write(fd, event(1, 30, 1)); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-keys:
		if code != 30 {
			t.Fatalf("got key %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no key reported")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Listen did not stop on cancel")
	}
}
