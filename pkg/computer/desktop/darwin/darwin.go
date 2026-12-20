//go:build darwin && cgo

package darwin

/*
#cgo LDFLAGS: -framework ApplicationServices -framework CoreFoundation -framework CoreGraphics
#include <ApplicationServices/ApplicationServices.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

// screen_access reports Screen Recording permission, asking for it when ask
// is set (macOS shows its prompt once, then points to System Settings).
static int screen_access(int ask) {
	if (CGPreflightScreenCaptureAccess()) return 1;
	if (ask) CGRequestScreenCaptureAccess();
	return 0;
}

// input_access reports Accessibility permission, which posting input
// needs, prompting when ask is set.
static int input_access(int ask) {
	if (!ask) return AXIsProcessTrusted();
	const void *keys[] = { kAXTrustedCheckOptionPrompt };
	const void *values[] = { kCFBooleanTrue };
	CFDictionaryRef options = CFDictionaryCreate(NULL, keys, values, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	Boolean trusted = AXIsProcessTrustedWithOptions(options);
	CFRelease(options);
	return trusted;
}

static CGPoint pointer_location(void) {
	CGEventRef event = CGEventCreate(NULL);
	CGPoint at = CGEventGetLocation(event);
	CFRelease(event);
	return at;
}

static void post_mouse(CGEventType type, double x, double y, CGMouseButton button, int click, CGEventFlags flags) {
	CGEventRef event = CGEventCreateMouseEvent(NULL, type, CGPointMake(x, y), button);
	if (!event) return;
	if (click > 0) CGEventSetIntegerValueField(event, kCGMouseEventClickState, click);
	CGEventSetFlags(event, flags);
	CGEventPost(kCGHIDEventTap, event);
	CFRelease(event);
}

// post_scroll turns the wheel: dy notches down and dx right when positive.
// macOS's wheel 1 scrolls up and wheel 2 left when positive.
static void post_scroll(int dy, int dx, CGEventFlags flags) {
	CGEventRef event = CGEventCreateScrollWheelEvent2(NULL, kCGScrollEventUnitLine, 2, -dy, -dx, 0);
	if (!event) return;
	CGEventSetFlags(event, flags);
	CGEventPost(kCGHIDEventTap, event);
	CFRelease(event);
}

static void post_key(CGKeyCode code, int down, CGEventFlags flags) {
	CGEventRef event = CGEventCreateKeyboardEvent(NULL, code, down ? true : false);
	if (!event) return;
	CGEventSetFlags(event, flags);
	CGEventPost(kCGHIDEventTap, event);
	CFRelease(event);
}

// post_text types characters whatever the keyboard layout: a key event
// carrying them as its Unicode string.
static void post_text(const UniChar *chars, int length) {
	CGEventRef down = CGEventCreateKeyboardEvent(NULL, 0, true);
	CGEventRef up = CGEventCreateKeyboardEvent(NULL, 0, false);
	if (down && up) {
		CGEventKeyboardSetUnicodeString(down, length, chars);
		CGEventKeyboardSetUnicodeString(up, length, chars);
		CGEventSetFlags(down, 0);
		CGEventSetFlags(up, 0);
		CGEventPost(kCGHIDEventTap, down);
		CGEventPost(kCGHIDEventTap, up);
	}
	if (down) CFRelease(down);
	if (up) CFRelease(up);
}

*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// Desktop drives macOS: ScreenCaptureKit captures (screen.go), CGEvent
// posts input. Screen coordinates are points, with the main display's
// top-left at 0,0.
type Desktop struct {
	mu sync.Mutex
	// flags are the modifiers held down; macOS applies them per event.
	flags C.CGEventFlags
	// held are the buttons held down, so a move while one is held drags.
	held map[desktop.Button]bool
}

// Open returns the macOS backend. Permissions are checked by each call, so
// the bridge starts without them and the person grants them when asked.
func Open() (*Desktop, error) {
	return &Desktop{held: map[desktop.Button]bool{}}, nil
}

func (*Desktop) Close() error { return nil }

// Position is where the person's pointer is (client.Cursor).
func (d *Desktop) Position(context.Context) (image.Point, error) {
	at := C.pointer_location()
	return image.Pt(int(math.Round(float64(at.x))), int(math.Round(float64(at.y)))), nil
}

var (
	errScreenRecording = errors.New("macOS has not allowed the bridge to see the screen: turn it on in System Settings → Privacy & Security → Screen Recording, restart the bridge, and try again")
	errAccessibility   = errors.New("macOS has not allowed the bridge to use the pointer and keyboard: turn it on in System Settings → Privacy & Security → Accessibility, and try again")
)

// screenAllowed reports Screen Recording permission, asking for it the
// first time it is missing.
func screenAllowed() bool { return C.screen_access(1) != 0 }

// inputAsked is whether the bridge already showed macOS's Accessibility
// prompt; it shows once per run, and every later call only checks.
var inputAsked atomic.Bool

func requireInput() error {
	ask := C.int(0)
	if !inputAsked.Swap(true) {
		ask = 1
	}
	if C.input_access(ask) == 0 {
		return errAccessibility
	}
	return nil
}

// mouseEvents are each button's down, up and dragged event types and its
// CGMouseButton.
func mouseEvents(button desktop.Button) (down, up, dragged C.CGEventType, which C.CGMouseButton) {
	switch button {
	case desktop.ButtonRight:
		return C.kCGEventRightMouseDown, C.kCGEventRightMouseUp, C.kCGEventRightMouseDragged, C.kCGMouseButtonRight
	case desktop.ButtonMiddle:
		return C.kCGEventOtherMouseDown, C.kCGEventOtherMouseUp, C.kCGEventOtherMouseDragged, C.kCGMouseButtonCenter
	}
	return C.kCGEventLeftMouseDown, C.kCGEventLeftMouseUp, C.kCGEventLeftMouseDragged, C.kCGMouseButtonLeft
}

func (d *Desktop) MoveTo(_ context.Context, at image.Point) error {
	if err := requireInput(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	kind, which := C.CGEventType(C.kCGEventMouseMoved), C.CGMouseButton(C.kCGMouseButtonLeft)
	for _, button := range []desktop.Button{desktop.ButtonLeft, desktop.ButtonRight, desktop.ButtonMiddle} {
		if d.held[button] {
			_, _, kind, which = mouseEvents(button)
			break
		}
	}
	C.post_mouse(kind, C.double(at.X), C.double(at.Y), which, 0, d.flags)
	return nil
}

func (d *Desktop) Button(_ context.Context, button desktop.Button, down bool, click int) error {
	if err := requireInput(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	pressed, released, _, which := mouseEvents(button)
	kind := released
	if down {
		kind = pressed
	}
	d.held[button] = down
	at := C.pointer_location()
	C.post_mouse(kind, C.double(at.x), C.double(at.y), which, C.int(click), d.flags)
	return nil
}

func (d *Desktop) Scroll(_ context.Context, dx, dy int) error {
	if err := requireInput(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	C.post_scroll(C.int(dy), C.int(dx), d.flags)
	return nil
}

// macKeys are the virtual key codes (kVK_*) of the named keys and of the
// characters on a US keyboard; shortcuts with characters use these
// positions.
var macKeys = map[string]uint16{
	"ctrl": 0x3B, "shift": 0x38, "alt": 0x3A, "cmd": 0x37,
	"enter": 0x24, "tab": 0x30, "escape": 0x35, "backspace": 0x33, "delete": 0x75,
	"space": 0x31, "insert": 0x72,
	"up": 0x7E, "down": 0x7D, "left": 0x7B, "right": 0x7C,
	"home": 0x73, "end": 0x77, "pageup": 0x74, "pagedown": 0x79, "capslock": 0x39,
	"f1": 0x7A, "f2": 0x78, "f3": 0x63, "f4": 0x76, "f5": 0x60, "f6": 0x61,
	"f7": 0x62, "f8": 0x64, "f9": 0x65, "f10": 0x6D, "f11": 0x67, "f12": 0x6F,
	"a": 0x00, "s": 0x01, "d": 0x02, "f": 0x03, "h": 0x04, "g": 0x05, "z": 0x06, "x": 0x07,
	"c": 0x08, "v": 0x09, "b": 0x0B, "q": 0x0C, "w": 0x0D, "e": 0x0E, "r": 0x0F, "y": 0x10,
	"t": 0x11, "1": 0x12, "2": 0x13, "3": 0x14, "4": 0x15, "6": 0x16, "5": 0x17, "=": 0x18,
	"9": 0x19, "7": 0x1A, "-": 0x1B, "8": 0x1C, "0": 0x1D, "]": 0x1E, "o": 0x1F, "u": 0x20,
	"[": 0x21, "i": 0x22, "p": 0x23, "l": 0x25, "j": 0x26, "'": 0x27, "k": 0x28, ";": 0x29,
	"\\": 0x2A, ",": 0x2B, "/": 0x2C, "n": 0x2D, "m": 0x2E, ".": 0x2F, "`": 0x32,
}

var macModifierFlags = map[string]C.CGEventFlags{
	"ctrl": C.kCGEventFlagMaskControl, "shift": C.kCGEventFlagMaskShift,
	"alt": C.kCGEventFlagMaskAlternate, "cmd": C.kCGEventFlagMaskCommand,
}

func (d *Desktop) Key(_ context.Context, key desktop.Key, down bool) error {
	name := key.Name
	if name == "" {
		name = strings.ToLower(string(key.Rune))
	}
	code, ok := macKeys[name]
	if !ok {
		if name == "printscreen" {
			return errors.New("macOS has no Print Screen key; press cmd+shift+3 for a screenshot")
		}
		return fmt.Errorf("there is no key for %s on a Mac keyboard; type the character with type instead", key.Label())
	}
	if err := requireInput(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if flag, modifier := macModifierFlags[name]; modifier {
		if down {
			d.flags |= flag
		} else {
			d.flags &^= flag
		}
	}
	C.post_key(C.CGKeyCode(code), boolInt(down), d.flags)
	return nil
}

func boolInt(value bool) C.int {
	if value {
		return 1
	}
	return 0
}

func (d *Desktop) Type(ctx context.Context, text string) error {
	if err := requireInput(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range text {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r == '\n' || r == '\r' || r == '\t' {
			code := macKeys["enter"]
			if r == '\t' {
				code = macKeys["tab"]
			}
			C.post_key(C.CGKeyCode(code), 1, 0)
			C.post_key(C.CGKeyCode(code), 0, 0)
			continue
		}
		units := utf16.Encode([]rune{r})
		C.post_text((*C.UniChar)(unsafe.Pointer(&units[0])), C.int(len(units)))
		// Some apps drop characters that arrive faster than they read them.
		time.Sleep(time.Millisecond)
	}
	return nil
}
