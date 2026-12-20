//go:build linux

package hyprland

import (
	"context"
	"image"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

func TestCursorPointMapsThroughTheLayout(t *testing.T) {
	double := func(r image.Rectangle) image.Rectangle { return image.Rectangle{Min: r.Min.Mul(2), Max: r.Max.Mul(2)} }
	if got := pointToScreen(image.Pt(100, 40), double); got != image.Pt(200, 80) {
		t.Fatalf("pointToScreen = %v, want 200,80", got)
	}
}

// fakeHyprland answers Hyprland's IPC socket with reply for each command
// it reads, and records the commands.
func fakeHyprland(t *testing.T, reply func(command string) string) *[]string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "axiom-hypr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "test")
	if err := os.MkdirAll(filepath.Join(dir, "hypr", "test"), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "hypr", "test", ".socket.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var commands []string
	var mu sync.Mutex
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4096)
			n, _ := conn.Read(buf)
			mu.Lock()
			commands = append(commands, string(buf[:n]))
			mu.Unlock()
			io.WriteString(conn, reply(string(buf[:n])))
			conn.Close()
		}
	}()
	return &commands
}

// A Lua config (Hyprland 0.57) refuses the old focuswindow dispatch; the
// window is focused with hl.dsp.focus, and later focuses go straight to it.
func TestFocusSpeaksTheLuaConfigsDispatch(t *testing.T) {
	luaDispatch.Store(false)
	t.Cleanup(func() { luaDispatch.Store(false) })
	commands := fakeHyprland(t, func(command string) string {
		if strings.HasPrefix(command, "dispatch hl.dsp.focus(") {
			return "ok"
		}
		return `error: 3 [string "return hl.dispatch(focuswindow address:0x5567..."]:1: ')' expected near 'address'`
	})
	window := desktop.Window{ID: "0x5567"}
	for range 2 {
		if err := (Windows{}).Focus(context.Background(), window); err != nil {
			t.Fatalf("Focus: %v", err)
		}
	}
	want := []string{"dispatch focuswindow address:0x5567", `dispatch hl.dsp.focus({window = "address:0x5567"})`, `dispatch hl.dsp.focus({window = "address:0x5567"})`}
	if !slices.Equal(*commands, want) {
		t.Fatalf("commands = %q, want %q", *commands, want)
	}
}

// Any other config takes the old dispatch, and its refusals stay errors.
func TestFocusKeepsTheOldDispatch(t *testing.T) {
	luaDispatch.Store(false)
	commands := fakeHyprland(t, func(command string) string {
		if command == "dispatch focuswindow address:0x2" {
			return "ok"
		}
		return "No such window found"
	})
	if err := (Windows{}).Focus(context.Background(), desktop.Window{ID: "0x2"}); err != nil {
		t.Fatalf("Focus: %v", err)
	}
	err := (Windows{}).Focus(context.Background(), desktop.Window{ID: "0x3"})
	if err == nil || !strings.Contains(err.Error(), "No such window found") || luaDispatch.Load() {
		t.Fatalf("Focus = %v, want Hyprland's refusal", err)
	}
	if len(*commands) != 2 {
		t.Fatalf("commands = %q", *commands)
	}
}
