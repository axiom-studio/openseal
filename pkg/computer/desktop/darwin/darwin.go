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

// input_access reports Accessibility permission, which posting input and
// reading other apps' elements need, prompting when ask is set.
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

typedef struct {
	int depth;
	char *role;
	char *name;
	char *value;
	double x, y, w, h;
	int has_frame;
	int focused;
	int enabled;
	// ref finds the element again (elements.go): root, then the index of
	// each child on the way down from it.
	char *ref;
} ax_node;

typedef struct {
	ax_node *nodes;
	int count;
	int capacity;
	int limit;
	int truncated;
	// root names the walk's root: "w" and the pid for an app's focused
	// window, "a" and the pid for the app; path[d] is the child index
	// taken at depth d.
	char root[24];
	int path[66];
} ax_tree;

// ax_ref is the ref of the element at depth on the walk's path.
static char *ax_ref(ax_tree *tree, int depth) {
	char buffer[24 + 66 * 12];
	int n = snprintf(buffer, sizeof buffer, "%s", tree->root);
	for (int i = 1; i <= depth && n > 0 && n < (int)sizeof buffer; i++) {
		n += snprintf(buffer + n, sizeof buffer - n, ".%d", tree->path[i]);
	}
	return strdup(buffer);
}

static char *cf_string(CFTypeRef value) {
	if (!value || CFGetTypeID(value) != CFStringGetTypeID()) return NULL;
	CFStringRef text = (CFStringRef)value;
	CFIndex size = CFStringGetMaximumSizeForEncoding(CFStringGetLength(text), kCFStringEncodingUTF8) + 1;
	char *out = malloc(size);
	if (!out) return NULL;
	if (!CFStringGetCString(text, out, size, kCFStringEncodingUTF8)) {
		free(out);
		return NULL;
	}
	return out;
}

static CFTypeRef ax_copy(AXUIElementRef element, CFStringRef attribute) {
	CFTypeRef value = NULL;
	if (AXUIElementCopyAttributeValue(element, attribute, &value) != kAXErrorSuccess) return NULL;
	return value;
}

static char *ax_string(AXUIElementRef element, CFStringRef attribute) {
	CFTypeRef value = ax_copy(element, attribute);
	if (!value) return NULL;
	char *out = cf_string(value);
	CFRelease(value);
	return out;
}

static int ax_bool(AXUIElementRef element, CFStringRef attribute, int fallback) {
	CFTypeRef value = ax_copy(element, attribute);
	if (!value) return fallback;
	int out = fallback;
	if (CFGetTypeID(value) == CFBooleanGetTypeID()) out = CFBooleanGetValue((CFBooleanRef)value) ? 1 : 0;
	CFRelease(value);
	return out;
}

static int ax_frame(AXUIElementRef element, ax_node *node) {
	CFTypeRef position = ax_copy(element, kAXPositionAttribute);
	CFTypeRef size = ax_copy(element, kAXSizeAttribute);
	CGPoint at;
	CGSize extent;
	int ok = position && size &&
		CFGetTypeID(position) == AXValueGetTypeID() && CFGetTypeID(size) == AXValueGetTypeID() &&
		AXValueGetValue((AXValueRef)position, kAXValueCGPointType, &at) &&
		AXValueGetValue((AXValueRef)size, kAXValueCGSizeType, &extent);
	if (ok) {
		node->x = at.x;
		node->y = at.y;
		node->w = extent.width;
		node->h = extent.height;
	}
	if (position) CFRelease(position);
	if (size) CFRelease(size);
	return ok;
}

static void ax_walk(ax_tree *tree, AXUIElementRef element, int depth) {
	if (tree->count >= tree->limit) {
		tree->truncated = 1;
		return;
	}
	if (depth > 64) return;
	if (tree->count == tree->capacity) {
		int capacity = tree->capacity ? tree->capacity * 2 : 64;
		ax_node *grown = realloc(tree->nodes, capacity * sizeof(ax_node));
		if (!grown) {
			tree->truncated = 1;
			return;
		}
		tree->nodes = grown;
		tree->capacity = capacity;
	}
	// node is only used before the walk below grows the array.
	ax_node *node = &tree->nodes[tree->count++];
	memset(node, 0, sizeof(*node));
	node->depth = depth;
	node->role = ax_string(element, kAXRoleAttribute);
	node->name = ax_string(element, kAXTitleAttribute);
	if (!node->name || !node->name[0]) {
		free(node->name);
		node->name = ax_string(element, kAXDescriptionAttribute);
	}
	if (!node->role || strcmp(node->role, "AXSecureTextField") != 0) {
		node->value = ax_string(element, kAXValueAttribute);
	}
	node->focused = ax_bool(element, kAXFocusedAttribute, 0);
	node->enabled = ax_bool(element, kAXEnabledAttribute, 1);
	// An element with nothing to say, a group or a split view, is only
	// walked through: it would use up the limit and tell the reader nothing.
	if ((!node->name || !node->name[0]) && (!node->value || !node->value[0]) && !node->focused) {
		free(node->role);
		free(node->name);
		free(node->value);
		tree->count--;
	} else {
		node->has_frame = ax_frame(element, node);
		node->ref = ax_ref(tree, depth);
	}
	CFTypeRef children = ax_copy(element, kAXChildrenAttribute);
	if (!children) return;
	if (CFGetTypeID(children) == CFArrayGetTypeID()) {
		CFIndex count = CFArrayGetCount((CFArrayRef)children);
		for (CFIndex i = 0; i < count && !tree->truncated; i++) {
			tree->path[depth + 1] = (int)i;
			ax_walk(tree, (AXUIElementRef)CFArrayGetValueAtIndex((CFArrayRef)children, i), depth + 1);
		}
	}
	CFRelease(children);
}

// ax_expose asks app to build its accessibility tree. Apps built on
// Chromium, Electron's among them, build it only for assistive technology
// that asks: VoiceOver, or a client setting AXManualAccessibility, which
// unlike AXEnhancedUserInterface changes nothing else about the app. Other
// apps refuse the attribute, which is fine.
static void ax_expose(AXUIElementRef app) {
	AXUIElementSetAttributeValue(app, CFSTR("AXManualAccessibility"), kCFBooleanTrue);
}

// ax_read reads the focused window, or every app with a window on screen
// (from the window list, front to back). It returns 0, or 2 when nothing
// has focus.
static int ax_read(int screen, int limit, ax_tree *tree, char **app_name, char **window_name) {
	tree->limit = limit;
	// The system-wide element's timeout is every element's: a hung app
	// must not stall the read.
	AXUIElementRef system = AXUIElementCreateSystemWide();
	AXUIElementSetMessagingTimeout(system, 1.0);
	if (!screen) {
		CFTypeRef app = ax_copy(system, kAXFocusedApplicationAttribute);
		CFRelease(system);
		if (!app) return 2;
		ax_expose((AXUIElementRef)app);
		pid_t pid = 0;
		AXUIElementGetPid((AXUIElementRef)app, &pid);
		// Our own window is never read: AppKit answers a process's own
		// accessibility calls on the calling thread, and WebKit kills the
		// app when that isn't the main thread.
		if (pid == getpid()) {
			CFRelease(app);
			return 2;
		}
		snprintf(tree->root, sizeof tree->root, "w%d", (int)pid);
		*app_name = ax_string((AXUIElementRef)app, kAXTitleAttribute);
		CFTypeRef window = ax_copy((AXUIElementRef)app, kAXFocusedWindowAttribute);
		CFRelease(app);
		if (!window) return 2;
		*window_name = ax_string((AXUIElementRef)window, kAXTitleAttribute);
		ax_walk(tree, (AXUIElementRef)window, 0);
		CFRelease(window);
		return 0;
	}
	CFRelease(system);
	CFArrayRef windows = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
	if (!windows) return 2;
	pid_t seen[64];
	int seen_count = 0;
	for (CFIndex i = 0; i < CFArrayGetCount(windows) && !tree->truncated; i++) {
		CFDictionaryRef info = (CFDictionaryRef)CFArrayGetValueAtIndex(windows, i);
		int layer = 0;
		int pid = 0;
		CFNumberRef number = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowLayer);
		if (number) CFNumberGetValue(number, kCFNumberIntType, &layer);
		if (layer != 0) continue;
		number = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowOwnerPID);
		if (!number || !CFNumberGetValue(number, kCFNumberIntType, &pid)) continue;
		int known = 0;
		for (int j = 0; j < seen_count; j++) known |= seen[j] == pid;
		if (known || seen_count == 64 || pid == getpid()) continue;
		seen[seen_count++] = pid;
		AXUIElementRef app = AXUIElementCreateApplication(pid);
		ax_expose(app);
		snprintf(tree->root, sizeof tree->root, "a%d", pid);
		ax_walk(tree, app, 0);
		CFRelease(app);
	}
	CFRelease(windows);
	return 0;
}

static void ax_free(ax_tree *tree, char *app_name, char *window_name) {
	for (int i = 0; i < tree->count; i++) {
		free(tree->nodes[i].role);
		free(tree->nodes[i].name);
		free(tree->nodes[i].value);
		free(tree->nodes[i].ref);
	}
	free(tree->nodes);
	free(app_name);
	free(window_name);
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
// posts input and the AX API reads the tree. Screen coordinates are points, with
// the main display's top-left at 0,0.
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
	errAccessibility   = errors.New("macOS has not allowed the bridge to use the pointer and keyboard or read windows: turn it on in System Settings → Privacy & Security → Accessibility, and try again")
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

func (d *Desktop) Tree(ctx context.Context, screen bool, maxNodes int) (desktop.Tree, error) {
	if err := requireInput(); err != nil {
		return desktop.Tree{}, err
	}
	var (
		raw    C.ax_tree
		app    *C.char
		window *C.char
	)
	status := C.ax_read(boolInt(screen), C.int(maxNodes), &raw, &app, &window)
	defer C.ax_free(&raw, app, window)
	if status != 0 {
		return desktop.Tree{}, errors.New("no window has focus, or its app does not expose its accessibility tree; take a screenshot with text true to read its text instead")
	}
	tree := desktop.Tree{App: goString(app), Window: goString(window), Truncated: raw.truncated != 0, Nodes: make([]desktop.Node, 0, int(raw.count))}
	if raw.count == 0 {
		return tree, nil
	}
	for _, n := range unsafe.Slice(raw.nodes, int(raw.count)) {
		node := desktop.Node{Depth: int(n.depth), Role: strings.TrimPrefix(goString(n.role), "AX"), Name: goString(n.name), Value: goString(n.value),
			Focused: n.focused != 0, Disabled: n.enabled == 0, Ref: goString(n.ref)}
		if n.has_frame != 0 && n.w > 0 && n.h > 0 {
			x, y := int(math.Round(float64(n.x))), int(math.Round(float64(n.y)))
			node.Bounds = image.Rect(x, y, x+int(math.Round(float64(n.w))), y+int(math.Round(float64(n.h))))
		}
		tree.Nodes = append(tree.Nodes, node)
	}
	return tree, nil
}

func goString(text *C.char) string {
	if text == nil {
		return ""
	}
	return C.GoString(text)
}
