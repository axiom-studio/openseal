//go:build darwin && cgo

package darwin

/*
#cgo LDFLAGS: -framework ApplicationServices -framework CoreFoundation -framework CoreGraphics
#include <ApplicationServices/ApplicationServices.h>
#include <unistd.h>

enum { el_done = 0, el_no_action = 1, el_failed = 3 };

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

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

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
