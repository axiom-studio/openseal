//go:build windows

package windows

import (
	"context"
	"fmt"
	"image"
	"sort"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/kbinani/screenshot"
	winapi "golang.org/x/sys/windows"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// Desktop drives Windows with plain user32 calls: kbinani/screenshot
// captures through GDI, SendInput moves the pointer and presses keys, and
// UI Automation (uia_windows.go) reads the tree. The process is made
// DPI-aware first, so screen coordinates are physical pixels everywhere.
type Desktop struct {
	mu sync.Mutex
}

var (
	user32                            = winapi.NewLazySystemDLL("user32.dll")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procSetCursorPos                  = user32.NewProc("SetCursorPos")
	procSendInput                     = user32.NewProc("SendInput")
	procVkKeyScanW                    = user32.NewProc("VkKeyScanW")
	procGetForegroundWindow           = user32.NewProc("GetForegroundWindow")
)

var dpiOnce sync.Once

// Open makes the process DPI-aware, once, and returns the Windows backend.
func Open() (*Desktop, error) {
	dpiOnce.Do(func() {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 is -4; Windows before
		// 10 1703 only has the system-wide switch.
		if procSetProcessDpiAwarenessContext.Find() == nil {
			if ok, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3)); ok != 0 {
				return
			}
		}
		_, _, _ = procSetProcessDPIAware.Call()
	})
	return &Desktop{}, nil
}

func (*Desktop) Close() error { return nil }

func (d *Desktop) Displays(context.Context) ([]desktop.Display, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	count := screenshot.NumActiveDisplays()
	if count == 0 {
		return nil, fmt.Errorf("Windows reports no display")
	}
	displays := make([]desktop.Display, 0, count)
	for i := 0; i < count; i++ {
		bounds := screenshot.GetDisplayBounds(i)
		// The primary monitor is the one at the origin.
		displays = append(displays, desktop.Display{Bounds: bounds, Primary: bounds.Min == image.Point{}})
	}
	sort.SliceStable(displays, func(i, j int) bool { return displays[i].Primary && !displays[j].Primary })
	return displays, nil
}

func (d *Desktop) Capture(_ context.Context, area image.Rectangle, _ image.Point) (image.Image, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	picture, err := screenshot.CaptureRect(area)
	if err != nil {
		return nil, fmt.Errorf("capture the screen (a locked screen or a secure desktop such as a UAC prompt cannot be captured): %w", err)
	}
	return picture, nil
}

// INPUT and its MOUSEINPUT and KEYBDINPUT members, as SendInput takes them.
// Go lays out the union member after Type with the same padding C does.
type mouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keyboardInput struct {
	Vk, Scan  uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
	// The union is as large as its largest member, MOUSEINPUT.
	_ [8]byte
}

type mouseEvent struct {
	Type uint32
	Mi   mouseInput
}

type keyEvent struct {
	Type uint32
	Ki   keyboardInput
}

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800
	mouseHWheel     = 0x1000
	wheelDelta      = 120

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
)

func sendInput(event unsafe.Pointer, size uintptr) error {
	sent, _, err := procSendInput.Call(1, uintptr(event), size)
	if sent != 1 {
		return fmt.Errorf("Windows refused the input (an app running as administrator ignores input from the bridge): %v", err)
	}
	return nil
}

func sendMouse(flags uint32, data int32) error {
	event := mouseEvent{Type: inputMouse, Mi: mouseInput{MouseData: uint32(data), Flags: flags}}
	return sendInput(unsafe.Pointer(&event), unsafe.Sizeof(event))
}

func sendKey(vk, scan uint16, flags uint32) error {
	event := keyEvent{Type: inputKeyboard, Ki: keyboardInput{Vk: vk, Scan: scan, Flags: flags}}
	// SendInput checks cbSize against INPUT, the size of the mouse form.
	return sendInput(unsafe.Pointer(&event), unsafe.Sizeof(mouseEvent{}))
}

func (d *Desktop) MoveTo(_ context.Context, at image.Point) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ok, _, err := procSetCursorPos.Call(uintptr(int32(at.X)), uintptr(int32(at.Y))); ok == 0 {
		return fmt.Errorf("move the pointer: %v", err)
	}
	return nil
}

func (d *Desktop) Button(_ context.Context, button desktop.Button, down bool, _ int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	flags := map[desktop.Button][2]uint32{
		desktop.ButtonLeft:   {mouseLeftUp, mouseLeftDown},
		desktop.ButtonRight:  {mouseRightUp, mouseRightDown},
		desktop.ButtonMiddle: {mouseMiddleUp, mouseMiddleDown},
	}[button]
	if down {
		return sendMouse(flags[1], 0)
	}
	return sendMouse(flags[0], 0)
}

func (d *Desktop) Scroll(_ context.Context, dx, dy int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	// A positive wheel turns away from the person: up.
	if dy != 0 {
		if err := sendMouse(mouseWheel, int32(-dy*wheelDelta)); err != nil {
			return err
		}
	}
	if dx != 0 {
		return sendMouse(mouseHWheel, int32(dx*wheelDelta))
	}
	return nil
}

// Virtual-key codes of the named keys; extended keys need KEYEVENTF_EXTENDEDKEY.
var virtualKeys = map[string]uint16{
	"ctrl": 0x11, "shift": 0x10, "alt": 0x12, "cmd": 0x5B,
	"enter": 0x0D, "tab": 0x09, "escape": 0x1B, "backspace": 0x08, "delete": 0x2E,
	"space": 0x20, "insert": 0x2D,
	"up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
	"capslock": 0x14, "printscreen": 0x2C,
	"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75,
	"f7": 0x76, "f8": 0x77, "f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
}

var extendedKeys = map[uint16]bool{0x2E: true, 0x2D: true, 0x26: true, 0x28: true, 0x25: true, 0x27: true,
	0x24: true, 0x23: true, 0x21: true, 0x22: true, 0x5B: true, 0x2C: true}

func virtualKey(key desktop.Key) (uint16, error) {
	if key.Name != "" {
		vk, ok := virtualKeys[key.Name]
		if !ok {
			return 0, fmt.Errorf("%q is not a key", key.Name)
		}
		return vk, nil
	}
	units := utf16.Encode([]rune{key.Rune})
	if len(units) != 1 {
		return 0, fmt.Errorf("the keyboard layout has no key for %s; type the character with type instead", key.Label())
	}
	// The low byte is the key; the high byte the shift state, which a
	// combination names itself.
	scan, _, _ := procVkKeyScanW.Call(uintptr(units[0]))
	if int16(scan) == -1 {
		return 0, fmt.Errorf("the keyboard layout has no key for %s; type the character with type instead", key.Label())
	}
	return uint16(scan & 0xff), nil
}

func (d *Desktop) Key(_ context.Context, key desktop.Key, down bool) error {
	vk, err := virtualKey(key)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var flags uint32
	if extendedKeys[vk] {
		flags |= keyExtended
	}
	if !down {
		flags |= keyUp
	}
	return sendKey(vk, 0, flags)
}

func (d *Desktop) Type(ctx context.Context, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range text {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Line breaks and tabs are keys; everything else goes as Unicode,
		// whatever the keyboard layout.
		if vk, ok := map[rune]uint16{'\n': 0x0D, '\r': 0x0D, '\t': 0x09}[r]; ok {
			if err := sendKey(vk, 0, 0); err != nil {
				return err
			}
			if err := sendKey(vk, 0, keyUp); err != nil {
				return err
			}
			continue
		}
		for _, unit := range utf16.Encode([]rune{r}) {
			if err := sendKey(0, unit, keyUnicode); err != nil {
				return err
			}
			if err := sendKey(0, unit, keyUnicode|keyUp); err != nil {
				return err
			}
		}
		// Some apps drop characters that arrive faster than they read them.
		time.Sleep(time.Millisecond)
	}
	return nil
}

func (d *Desktop) Tree(ctx context.Context, screen bool, maxNodes int) (desktop.Tree, error) {
	window, _, _ := procGetForegroundWindow.Call()
	if !screen && window == 0 {
		return desktop.Tree{}, fmt.Errorf("no window has focus")
	}
	return readUIAutomation(ctx, window, screen, maxNodes)
}
