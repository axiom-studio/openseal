//go:build darwin && cgo

package darwin

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreGraphics -framework Vision
#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>
#import <Vision/Vision.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
	char *text;
	double x, y, w, h;
} ocr_line;

// ocr_read recognizes the lines of text in an RGBA picture with Vision.
// Boxes are in the picture's pixels, its top-left at 0,0. It returns how
// many lines it found, or -1 with *error set.
static int ocr_read(unsigned char *pixels, int width, int height, int stride, ocr_line **lines, char **error) {
	*lines = NULL;
	if (@available(macOS 10.15, *)) {
		@autoreleasepool {
			CGColorSpaceRef space = CGColorSpaceCreateDeviceRGB();
			CGContextRef context = CGBitmapContextCreate(pixels, width, height, 8, stride, space,
				kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big);
			CGColorSpaceRelease(space);
			if (!context) {
				*error = strdup("could not read the picture");
				return -1;
			}
			CGImageRef image = CGBitmapContextCreateImage(context);
			CGContextRelease(context);
			if (!image) {
				*error = strdup("could not read the picture");
				return -1;
			}
			VNRecognizeTextRequest *request = [[VNRecognizeTextRequest alloc] init];
			request.recognitionLevel = VNRequestTextRecognitionLevelAccurate;
			request.usesLanguageCorrection = YES;
			if (@available(macOS 13.0, *)) {
				request.automaticallyDetectsLanguage = YES;
			}
			VNImageRequestHandler *handler = [[VNImageRequestHandler alloc] initWithCGImage:image options:@{}];
			NSError *failure = nil;
			BOOL done = [handler performRequests:@[request] error:&failure];
			CGImageRelease(image);
			if (!done) {
				*error = strdup(failure ? failure.localizedDescription.UTF8String : "text recognition failed");
				return -1;
			}
			NSArray<VNRecognizedTextObservation *> *results = request.results;
			*lines = calloc(results.count ? results.count : 1, sizeof(ocr_line));
			if (!*lines) {
				*error = strdup("out of memory");
				return -1;
			}
			int count = 0;
			for (VNRecognizedTextObservation *observation in results) {
				VNRecognizedText *best = [[observation topCandidates:1] firstObject];
				if (!best || best.string.length == 0) continue;
				// Vision's boxes are normalized, with the origin at the
				// bottom-left.
				CGRect box = observation.boundingBox;
				ocr_line *line = &(*lines)[count++];
				line->text = strdup(best.string.UTF8String);
				line->x = box.origin.x * width;
				line->y = (1.0 - box.origin.y - box.size.height) * height;
				line->w = box.size.width * width;
				line->h = box.size.height * height;
			}
			return count;
		}
	}
	*error = strdup("recognizing text needs macOS 10.15 or later");
	return -1;
}

static void ocr_free(ocr_line *lines, int count) {
	for (int i = 0; i < count; i++) free(lines[i].text);
	free(lines);
}
*/
import "C"

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"math"
	"unsafe"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// ReadText recognizes the lines of text in picture with Vision, which every
// Mac since macOS 10.15 has, with their bounds in picture's pixels.
func (d *Desktop) ReadText(ctx context.Context, picture image.Image) ([]desktop.TextLine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bounds := picture.Bounds()
	rgba, ok := picture.(*image.RGBA)
	if !ok || rgba.Rect.Min != (image.Point{}) {
		rgba = image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
		draw.Draw(rgba, rgba.Rect, picture, bounds.Min, draw.Src)
	}
	if len(rgba.Pix) == 0 {
		return nil, nil
	}
	var (
		lines   *C.ocr_line
		failure *C.char
	)
	count := C.ocr_read((*C.uchar)(unsafe.Pointer(&rgba.Pix[0])), C.int(rgba.Rect.Dx()), C.int(rgba.Rect.Dy()), C.int(rgba.Stride), &lines, &failure)
	if count < 0 {
		message := goString(failure)
		C.free(unsafe.Pointer(failure))
		return nil, fmt.Errorf("recognize text with Vision: %s", message)
	}
	defer C.ocr_free(lines, count)
	result := make([]desktop.TextLine, 0, int(count))
	if count == 0 {
		return result, nil
	}
	for _, line := range unsafe.Slice(lines, int(count)) {
		x, y := int(math.Floor(float64(line.x))), int(math.Floor(float64(line.y)))
		box := image.Rect(x, y, int(math.Ceil(float64(line.x+line.w))), int(math.Ceil(float64(line.y+line.h))))
		result = append(result, desktop.TextLine{Text: goString(line.text), Bounds: box.Add(bounds.Min)})
	}
	return result, nil
}
