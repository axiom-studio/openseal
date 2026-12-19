//go:build darwin && cgo

package darwin

/*
#cgo LDFLAGS: -framework ApplicationServices -framework CoreFoundation -framework CoreGraphics
#include <ApplicationServices/ApplicationServices.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

enum { el_done = 0, el_no_action = 1, el_gone = 2, el_failed = 3 };
enum { el_press = 0, el_focus = 1, el_insert = 2 };

static CFTypeRef el_copy(AXUIElementRef element, CFStringRef attribute) {
	CFTypeRef value = NULL;
	if (AXUIElementCopyAttributeValue(element, attribute, &value) != kAXErrorSuccess) return NULL;
	return value;
}

// el_string_is reports whether element's attribute is the string want; a
// missing attribute is "".
static int el_string_is(AXUIElementRef element, CFStringRef attribute, const char *want, int skip_ax) {
	CFTypeRef value = el_copy(element, attribute);
	char buffer[1024] = "";
	if (value && CFGetTypeID(value) == CFStringGetTypeID()) {
		CFStringGetCString((CFStringRef)value, buffer, sizeof buffer, kCFStringEncodingUTF8);
	}
	if (value) CFRelease(value);
	const char *got = buffer;
	if (skip_ax && strncmp(got, "AX", 2) == 0) got += 2;
	return strncmp(got, want, sizeof buffer - 1) == 0;
}

// el_resolve finds the element ref names (darwin.go's ax_ref): "w" and a
// pid for that app's focused window, "a" and a pid for the app, then a
// "."-separated child index per level down. NULL when it is gone.
static AXUIElementRef el_resolve(const char *ref) {
	char kind = ref[0];
	if (kind != 'w' && kind != 'a') return NULL;
	char *end = NULL;
	long pid = strtol(ref + 1, &end, 10);
	// Never our own process: see ax_read.
	if (end == ref + 1 || pid <= 0 || pid == getpid()) return NULL;
	AXUIElementRef system = AXUIElementCreateSystemWide();
	AXUIElementSetMessagingTimeout(system, 1.0);
	CFRelease(system);
	AXUIElementRef at = AXUIElementCreateApplication((pid_t)pid);
	if (!at) return NULL;
	if (kind == 'w') {
		CFTypeRef window = el_copy(at, kAXFocusedWindowAttribute);
		CFRelease(at);
		if (!window) return NULL;
		at = (AXUIElementRef)window;
	}
	while (*end == '.') {
		const char *from = end + 1;
		long index = strtol(from, &end, 10);
		CFTypeRef children = end == from || index < 0 ? NULL : el_copy(at, kAXChildrenAttribute);
		CFRelease(at);
		if (!children) return NULL;
		if (CFGetTypeID(children) != CFArrayGetTypeID() || index >= CFArrayGetCount((CFArrayRef)children)) {
			CFRelease(children);
			return NULL;
		}
		at = (AXUIElementRef)CFRetain(CFArrayGetValueAtIndex((CFArrayRef)children, index));
		CFRelease(children);
	}
	if (*end != '\0') {
		CFRelease(at);
		return NULL;
	}
	return at;
}

// el_is reports whether element is still the one read: same role and
// name (its title, else its description, as the walk names it).
static int el_is(AXUIElementRef element, const char *role, const char *name) {
	if (!el_string_is(element, kAXRoleAttribute, role, 1)) return 0;
	CFTypeRef title = el_copy(element, kAXTitleAttribute);
	int titled = title && CFGetTypeID(title) == CFStringGetTypeID() && CFStringGetLength((CFStringRef)title) > 0;
	if (title) CFRelease(title);
	return el_string_is(element, titled ? kAXTitleAttribute : kAXDescriptionAttribute, name, 0);
}

// el_insert puts text in place of the element's selection, or after its
// string value when its selection can't be set.
static int el_insert_text(AXUIElementRef element, CFStringRef text) {
	Boolean settable = false;
	if (AXUIElementIsAttributeSettable(element, kAXSelectedTextAttribute, &settable) == kAXErrorSuccess && settable &&
		AXUIElementSetAttributeValue(element, kAXSelectedTextAttribute, text) == kAXErrorSuccess) {
		return el_done;
	}
	settable = false;
	if (AXUIElementIsAttributeSettable(element, kAXValueAttribute, &settable) != kAXErrorSuccess || !settable) return el_no_action;
	CFTypeRef value = el_copy(element, kAXValueAttribute);
	// A slider or a checkbox has a number for its value, not text.
	if (value && CFGetTypeID(value) != CFStringGetTypeID()) {
		CFRelease(value);
		return el_no_action;
	}
	CFMutableStringRef joined = CFStringCreateMutable(NULL, 0);
	if (value) CFStringAppend(joined, (CFStringRef)value);
	CFStringAppend(joined, text);
	int result = AXUIElementSetAttributeValue(element, kAXValueAttribute, joined) == kAXErrorSuccess ? el_done : el_no_action;
	CFRelease(joined);
	if (value) CFRelease(value);
	return result;
}

// el_act finds the element ref names, checks it is still the one with role
// and name, and presses, focuses or types into it.
static int el_act(const char *ref, const char *role, const char *name, int action, const UniChar *chars, int length) {
	AXUIElementRef element = el_resolve(ref);
	if (!element) return el_gone;
	int result = el_gone;
	if (el_is(element, role, name)) {
		switch (action) {
		case el_press: {
			AXError err = AXUIElementPerformAction(element, kAXPressAction);
			// CannotComplete is the app not answering in time, as when the
			// press opened a modal dialog: the press happened.
			result = err == kAXErrorSuccess || err == kAXErrorCannotComplete ? el_done : el_no_action;
			break;
		}
		case el_focus:
			result = AXUIElementSetAttributeValue(element, kAXFocusedAttribute, kCFBooleanTrue) == kAXErrorSuccess ? el_done : el_no_action;
			break;
		case el_insert: {
			CFStringRef text = CFStringCreateWithCharacters(NULL, chars, length);
			if (!text) {
				result = el_failed;
				break;
			}
			result = el_insert_text(element, text);
			CFRelease(text);
			break;
		}
		}
	}
	CFRelease(element);
	return result;
}

// click_to_pid posts clicks at x,y to the app whose window is frontmost
// there, marked for that window, without moving the pointer. It returns
// el_no_action when no ordinary window of another app is there (a menu,
// the Dock, the menu bar): those take the real pointer.
static int click_to_pid(double x, double y, CGMouseButton button, CGEventType down, CGEventType up, int clicks, CGEventFlags flags) {
	CFArrayRef windows = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
	if (!windows) return el_no_action;
	CGPoint at = CGPointMake(x, y);
	int self = (int)getpid(), pid = 0, layer = -1;
	int64_t number = 0;
	for (CFIndex i = 0; i < CFArrayGetCount(windows); i++) {
		CFDictionaryRef info = (CFDictionaryRef)CFArrayGetValueAtIndex(windows, i);
		int owner = 0;
		CFNumberRef value = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowOwnerPID);
		// The app's own overlays (the agent's pointer, the edge) take no
		// clicks.
		if (!value || !CFNumberGetValue(value, kCFNumberIntType, &owner) || owner == self) continue;
		CFDictionaryRef frame = (CFDictionaryRef)CFDictionaryGetValue(info, kCGWindowBounds);
		CGRect bounds;
		if (!frame || !CGRectMakeWithDictionaryRepresentation(frame, &bounds) || !CGRectContainsPoint(bounds, at)) continue;
		value = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowLayer);
		if (value) CFNumberGetValue(value, kCFNumberIntType, &layer);
		value = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowNumber);
		if (value) CFNumberGetValue(value, kCFNumberSInt64Type, &number);
		pid = owner;
		break;
	}
	CFRelease(windows);
	if (pid == 0 || layer != 0 || number == 0) return el_no_action;
	for (int click = 1; click <= clicks; click++) {
		for (int pass = 0; pass < 2; pass++) {
			CGEventRef event = CGEventCreateMouseEvent(NULL, pass == 0 ? down : up, at, button);
			if (!event) return el_failed;
			CGEventSetIntegerValueField(event, kCGMouseEventClickState, click);
			CGEventSetIntegerValueField(event, kCGMouseEventWindowUnderMousePointer, number);
			CGEventSetIntegerValueField(event, kCGMouseEventWindowUnderMousePointerThatCanHandleThisEvent, number);
			CGEventSetFlags(event, flags);
			CGEventPostToPid((pid_t)pid, event);
			CFRelease(event);
		}
	}
	return el_done;
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"unicode/utf16"
	"unsafe"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// act presses, focuses or types into node through the AX API, after
// finding it again by its Ref and checking it is still the element read.
func act(node desktop.Node, action C.int, text string) error {
	if node.Ref == "" {
		return fmt.Errorf("%w: it has no accessibility handle", desktop.ErrNoAction)
	}
	if err := requireInput(); err != nil {
		return err
	}
	ref, role, name := C.CString(node.Ref), C.CString(node.Role), C.CString(node.Name)
	defer C.free(unsafe.Pointer(ref))
	defer C.free(unsafe.Pointer(role))
	defer C.free(unsafe.Pointer(name))
	units := utf16.Encode([]rune(text))
	var chars *C.UniChar
	if len(units) > 0 {
		chars = (*C.UniChar)(unsafe.Pointer(&units[0]))
	}
	switch C.el_act(ref, role, name, action, chars, C.int(len(units))) {
	case C.el_done:
		return nil
	case C.el_no_action:
		return fmt.Errorf("%w: the element refused it", desktop.ErrNoAction)
	case C.el_gone:
		return fmt.Errorf("%w: the element changed or is gone", desktop.ErrNoAction)
	}
	return errors.New("macOS could not act on the element")
}

// Press runs the element's AXPress action (client.Elements).
func (*Desktop) Press(_ context.Context, node desktop.Node) error { return act(node, C.el_press, "") }

// Focus gives the element the keyboard focus.
func (*Desktop) Focus(_ context.Context, node desktop.Node) error { return act(node, C.el_focus, "") }

// Insert puts text in place of the element's selection, or after its
// value.
func (*Desktop) Insert(_ context.Context, node desktop.Node, text string) error {
	return act(node, C.el_insert, text)
}

// ClickAt posts the clicks to the app whose window is at at, so the
// person's pointer stays where it is (client.Clicker). Held modifiers
// apply.
func (d *Desktop) ClickAt(_ context.Context, at image.Point, button desktop.Button, clicks int) error {
	if err := requireInput(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	down, up, _, which := mouseEvents(button)
	switch C.click_to_pid(C.double(at.X), C.double(at.Y), which, down, up, C.int(clicks), d.flags) {
	case C.el_done:
		return nil
	case C.el_no_action:
		return fmt.Errorf("%w: no app window there takes clicks without the pointer", desktop.ErrNoAction)
	}
	return errors.New("macOS could not make the click")
}
