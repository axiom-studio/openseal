//go:build darwin && cgo

package darwin

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreGraphics -framework ScreenCaptureKit
#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

// display_list fills ids and bounds (points, the main display's top-left
// at 0,0) with the active displays, the main one first, and returns how
// many there are.
static int display_list(CGDirectDisplayID *ids, CGRect *bounds, uint32_t max) {
	uint32_t count = 0;
	if (CGGetActiveDisplayList(max, ids, &count) != kCGErrorSuccess) return 0;
	CGDirectDisplayID main = CGMainDisplayID();
	for (uint32_t i = 1; i < count; i++) {
		if (ids[i] == main) {
			ids[i] = ids[0];
			ids[0] = main;
			break;
		}
	}
	for (uint32_t i = 0; i < count; i++) bounds[i] = CGDisplayBounds(ids[i]);
	return (int)count;
}

// sck_wait waits for a ScreenCaptureKit completion handler; 0 when it
// answered in time.
static long sck_wait(dispatch_semaphore_t done) {
	return dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC));
}

static char *sck_error(NSError *error, const char *fallback) {
	if (error) return strdup([[error localizedDescription] UTF8String]);
	return strdup(fallback);
}

// sck_shared is the displays and apps ScreenCaptureKit may capture, kept
// between shots: asking for them costs more than a screenshot. refresh
// asks again, as after a display was connected.
static id sck_cached;

static SCShareableContent *sck_shared(BOOL refresh, char **error) API_AVAILABLE(macos(14.0));
static int sck_capture_14(CGDirectDisplayID display, CGRect rect, int width, int height, unsigned char *rgba, char **error) API_AVAILABLE(macos(14.0));

static SCShareableContent *sck_shared(BOOL refresh, char **error) {
	if (sck_cached && !refresh) return (SCShareableContent *)sck_cached;
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	__block SCShareableContent *found = nil;
	__block NSError *failure = nil;
	[SCShareableContent getShareableContentExcludingDesktopWindows:NO onScreenWindowsOnly:YES
		completionHandler:^(SCShareableContent *content, NSError *problem) {
			found = content;
			failure = problem;
			dispatch_semaphore_signal(done);
		}];
	if (sck_wait(done) != 0) {
		*error = strdup("macOS did not list the displays in time");
		return nil;
	}
	if (!found) {
		*error = sck_error(failure, "macOS did not list the displays");
		return nil;
	}
	sck_cached = found;
	return found;
}

// sck_capture_14 captures rect (points, relative to the display's corner)
// of display at width × height pixels into rgba, width × height × 4 bytes
// of RGBA. It leaves out this app's own windows: the agent's pointer and
// the screen's edge are not part of what the agent sees. It returns 0, or
// 1 with *error set.
static int sck_capture_14(CGDirectDisplayID display, CGRect rect, int width, int height, unsigned char *rgba, char **error) {
	SCDisplay *target = nil;
	SCRunningApplication *mine = nil;
	for (int attempt = 0; attempt < 2 && !target; attempt++) {
		SCShareableContent *content = sck_shared(attempt > 0, error);
		if (!content) return 1;
		for (SCDisplay *d in content.displays) {
			if (d.displayID == display) target = d;
		}
		for (SCRunningApplication *app in content.applications) {
			if (app.processID == getpid()) mine = app;
		}
	}
	if (!target) {
		*error = strdup("macOS does not offer this display for capture");
		return 1;
	}
	SCContentFilter *filter = [[SCContentFilter alloc] initWithDisplay:target
		excludingApplications:(mine ? @[ mine ] : @[]) exceptingWindows:@[]];
	SCStreamConfiguration *config = [[SCStreamConfiguration alloc] init];
	config.sourceRect = rect;
	config.width = (size_t)width;
	config.height = (size_t)height;
	config.showsCursor = NO;
	config.captureResolution = SCCaptureResolutionBest;

	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	__block CGImageRef shot = NULL;
	__block NSError *failure = nil;
	[SCScreenshotManager captureImageWithFilter:filter configuration:config
		completionHandler:^(CGImageRef image, NSError *problem) {
			if (image) shot = CGImageRetain(image);
			failure = problem;
			dispatch_semaphore_signal(done);
		}];
	if (sck_wait(done) != 0) {
		*error = strdup("the screen did not answer in time");
		return 1;
	}
	if (!shot) {
		*error = sck_error(failure, "macOS could not capture the screen");
		return 1;
	}
	CGColorSpaceRef space = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
	CGContextRef context = CGBitmapContextCreate(rgba, (size_t)width, (size_t)height, 8, (size_t)width * 4, space,
		kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big);
	CGColorSpaceRelease(space);
	if (!context) {
		CGImageRelease(shot);
		*error = strdup("could not read the screenshot's pixels");
		return 1;
	}
	CGContextDrawImage(context, CGRectMake(0, 0, width, height), shot);
	CGContextRelease(context);
	CGImageRelease(shot);
	return 0;
}

// sck_capture is sck_capture_14 where macOS has it; 2 on older macOS.
static int sck_capture(CGDirectDisplayID display, double x, double y, double w, double h, int width, int height, unsigned char *rgba, char **error) {
	if (@available(macOS 14.0, *)) {
		@autoreleasepool {
			return sck_capture_14(display, CGRectMake(x, y, w, h), width, height, rgba, error);
		}
	}
	return 2;
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"unsafe"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// maxDisplays bounds the displays read.
const maxDisplays = 16

// screen is one active display: its id and bounds in points.
type screen struct {
	id     C.CGDirectDisplayID
	bounds image.Rectangle
}

func activeDisplays() []screen {
	var (
		ids    [maxDisplays]C.CGDirectDisplayID
		bounds [maxDisplays]C.CGRect
	)
	count := int(C.display_list(&ids[0], &bounds[0], maxDisplays))
	screens := make([]screen, 0, count)
	for i := range count {
		b := bounds[i]
		x, y := int(math.Round(float64(b.origin.x))), int(math.Round(float64(b.origin.y)))
		w, h := int(math.Round(float64(b.size.width))), int(math.Round(float64(b.size.height)))
		screens = append(screens, screen{id: ids[i], bounds: image.Rect(x, y, x+w, y+h)})
	}
	return screens
}

// Displays are the active displays in points, the main one first.
func (d *Desktop) Displays(context.Context) ([]desktop.Display, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	screens := activeDisplays()
	if len(screens) == 0 {
		return nil, errors.New("macOS reports no display")
	}
	displays := make([]desktop.Display, len(screens))
	for i, s := range screens {
		displays[i] = desktop.Display{Bounds: s.bounds, Primary: i == 0}
	}
	return displays, nil
}

// Capture takes area, in points, through ScreenCaptureKit, already scaled
// to size: macOS scales on the GPU, so a Retina display never comes back
// at full resolution to be shrunk here.
func (d *Desktop) Capture(_ context.Context, area image.Rectangle, size image.Point) (image.Image, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !screenAllowed() {
		return nil, errScreenRecording
	}
	var on *screen
	best := 0
	for _, s := range activeDisplays() {
		overlap := area.Intersect(s.bounds).Size()
		if covered := overlap.X * overlap.Y; covered > best {
			best, on = covered, &s
		}
	}
	if on == nil {
		return nil, errors.New("that part of the screen is on no display")
	}
	area = area.Intersect(on.bounds)
	if size.X <= 0 || size.Y <= 0 {
		size = area.Size()
	}
	picture := image.NewRGBA(image.Rectangle{Max: size})
	rect := area.Sub(on.bounds.Min)
	var failure *C.char
	status := C.sck_capture(on.id, C.double(rect.Min.X), C.double(rect.Min.Y), C.double(rect.Dx()), C.double(rect.Dy()),
		C.int(size.X), C.int(size.Y), (*C.uchar)(unsafe.Pointer(&picture.Pix[0])), &failure)
	switch status {
	case 0:
		return picture, nil
	case 2:
		return nil, fmt.Errorf("%w: seeing the screen needs macOS 14 or later", desktop.ErrUnsupported)
	}
	defer C.free(unsafe.Pointer(failure))
	return nil, fmt.Errorf("capture the screen: %s", C.GoString(failure))
}
