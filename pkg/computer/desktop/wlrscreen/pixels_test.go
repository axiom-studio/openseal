package wlrscreen

import (
	"fmt"
	"image"
	"image/color"
	"testing"
)

// testFrame is a w×h XRGB8888 frame whose pixel at x,y has red x and
// green y.
func testFrame(w, h int) frame {
	f := frame{width: w, height: h, stride: w*4 + 8, format: formatXRGB8888}
	f.data = make([]byte, f.stride*h)
	for y := range h {
		for x := range w {
			i := y*f.stride + x*4
			f.data[i], f.data[i+1], f.data[i+2] = 0, byte(y), byte(x)
		}
	}
	return f
}

func rgb(c color.Color) (byte, byte, byte) {
	r, g, b, _ := c.RGBA()
	return byte(r >> 8), byte(g >> 8), byte(b >> 8)
}

func TestDrawCopiesAnUprightFrame(t *testing.T) {
	f := testFrame(8, 4)
	dst := image.NewRGBA(image.Rect(0, 0, 8, 4))
	if err := f.draw(dst, image.Rect(0, 0, 8, 4)); err != nil {
		t.Fatal(err)
	}
	if r, g, b := rgb(dst.At(5, 3)); r != 5 || g != 3 || b != 0 {
		t.Errorf("pixel 5,3 = %d,%d,%d", r, g, b)
	}
	if dst.RGBAAt(0, 0).A != 0xff {
		t.Error("pixels must be opaque")
	}
}

func TestDrawConvertsOnlyTheRegion(t *testing.T) {
	f := testFrame(8, 4)
	dst := image.NewRGBA(image.Rect(2, 1, 5, 3))
	if err := f.draw(dst, image.Rect(0, 0, 8, 4)); err != nil {
		t.Fatal(err)
	}
	if r, g, _ := rgb(dst.At(4, 2)); r != 4 || g != 2 {
		t.Errorf("pixel 4,2 = %d,%d", r, g)
	}
}

func TestDrawReadsEveryFormat(t *testing.T) {
	for _, tc := range []struct {
		format uint32
		bytes  [4]byte
	}{
		{formatXRGB8888, [4]byte{30, 20, 10, 0}},
		{formatARGB8888, [4]byte{30, 20, 10, 0xff}},
		{formatXBGR8888, [4]byte{10, 20, 30, 0}},
		{formatABGR8888, [4]byte{10, 20, 30, 0xff}},
		// R 10<<2, G 20<<2, B 30<<2 at bits 20, 10, 0.
		{formatXRGB2101010, word(40<<20 | 80<<10 | 120)},
		{formatXBGR2101010, word(120<<20 | 80<<10 | 40)},
	} {
		f := frame{data: tc.bytes[:], width: 1, height: 1, stride: 4, format: tc.format}
		dst := image.NewRGBA(image.Rect(0, 0, 1, 1))
		if err := f.draw(dst, dst.Bounds()); err != nil {
			t.Fatal(err)
		}
		want := [3]byte{10, 20, 30}
		if r, g, b := rgb(dst.At(0, 0)); [3]byte{r, g, b} != want {
			t.Errorf("format %#x = %d,%d,%d, want %v", tc.format, r, g, b, want)
		}
	}
	bad := frame{data: make([]byte, 4), width: 1, height: 1, stride: 4, format: 0x36314752}
	if err := bad.draw(image.NewRGBA(image.Rect(0, 0, 1, 1)), image.Rect(0, 0, 1, 1)); err == nil {
		t.Error("an unknown format must fail")
	}
}

func word(v uint32) [4]byte { return [4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)} }

func TestDrawUndoesAQuarterTurn(t *testing.T) {
	// A monitor turned a quarter (transform 90): its 8×4 buffer shows as
	// 4×8, each shown pixel read from where source maps it.
	f := testFrame(8, 4)
	f.transform = 1
	if f.shown() != image.Pt(4, 8) {
		t.Fatalf("shown = %v", f.shown())
	}
	dst := image.NewRGBA(image.Rect(0, 0, 4, 8))
	if err := f.draw(dst, dst.Bounds()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []image.Point{{0, 0}, {3, 0}, {0, 7}, {2, 5}} {
		bx, by := f.source(p.X, p.Y, 4, 8)
		if r, g, _ := rgb(dst.At(p.X, p.Y)); int(r) != bx || int(g) != by {
			t.Errorf("shown %v = buffer %d,%d, drawn %d,%d", p, bx, by, r, g)
		}
	}
	// Every buffer pixel is shown exactly once.
	seen := map[[2]int]bool{}
	for y := range 8 {
		for x := range 4 {
			bx, by := f.source(x, y, 4, 8)
			if bx < 0 || by < 0 || bx >= 8 || by >= 4 || seen[[2]int{bx, by}] {
				t.Fatalf("source(%d,%d) = %d,%d", x, y, bx, by)
			}
			seen[[2]int{bx, by}] = true
		}
	}
}

func TestDrawFlipsAnInvertedFrame(t *testing.T) {
	f := testFrame(4, 4)
	f.yInvert = true
	dst := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if err := f.draw(dst, dst.Bounds()); err != nil {
		t.Fatal(err)
	}
	if _, g, _ := rgb(dst.At(1, 0)); g != 3 {
		t.Errorf("top row shows buffer row %d, want 3", g)
	}
}

func TestComposeScalesToTheDensestMonitor(t *testing.T) {
	// A 1920×1080 monitor beside a 2×-scaled 4K one (logical 1920×1080):
	// the picture is the 3840×1080 layout at 2×, as a portal shows it.
	layout := compose([]monitor{
		{logical: image.Rect(0, 0, 1920, 1080), pixels: image.Pt(1920, 1080)},
		{logical: image.Rect(1920, 0, 3840, 1080), pixels: image.Pt(3840, 2160)},
	})
	if layout.size() != image.Pt(7680, 2160) {
		t.Fatalf("size = %v", layout.size())
	}
	if got := layout.place(image.Rect(1920, 0, 3840, 1080)); got != image.Rect(3840, 0, 7680, 2160) {
		t.Errorf("second monitor at %v", got)
	}
}

func TestComposeKeepsAFractionalScale(t *testing.T) {
	// 2560×1440 at 1.5 is 1707×960 logical; the picture keeps its pixels.
	layout := compose([]monitor{{logical: image.Rect(0, 0, 1707, 960), pixels: image.Pt(2560, 1440)}})
	size := layout.size()
	if !near(size.X, 2560) || !near(size.Y, 1440) {
		t.Errorf("size = %v, want ≈2560×1440", size)
	}
}

func TestComposeStartsAtTheLayoutsCorner(t *testing.T) {
	layout := compose([]monitor{
		{logical: image.Rect(-1280, 0, 0, 1024), pixels: image.Pt(1280, 1024)},
		{logical: image.Rect(0, 0, 1920, 1080), pixels: image.Pt(1920, 1080)},
	})
	if got := layout.place(image.Rect(-1280, 0, 0, 1024)); got.Min != (image.Point{}) {
		t.Errorf("left monitor at %v, want the picture's corner", got)
	}
}

func TestDrawShrinksAFrameByAveragingItsBlocks(t *testing.T) {
	f := testFrame(8, 4)
	dst := image.NewRGBA(image.Rect(0, 0, 4, 2))
	if err := f.draw(dst, image.Rect(0, 0, 4, 2)); err != nil {
		t.Fatal(err)
	}
	// Pixel 1,1 averages buffer pixels x 2–3, y 2–3: red 2.5, green 2.5.
	if r, g, b := rgb(dst.At(1, 1)); r != 2 || g != 2 || b != 0 {
		t.Errorf("pixel 1,1 = %d,%d,%d", r, g, b)
	}
	if dst.RGBAAt(3, 1).A != 0xff {
		t.Error("pixels must be opaque")
	}
}

func TestDrawShrinksATenBitFrame(t *testing.T) {
	f := frame{width: 4, height: 2, stride: 16, format: formatXRGB2101010}
	f.data = make([]byte, f.stride*f.height)
	for i := 0; i < len(f.data); i += 4 {
		word := uint32(1023) << 20 // full red
		f.data[i], f.data[i+1], f.data[i+2], f.data[i+3] = byte(word), byte(word>>8), byte(word>>16), byte(word>>24)
	}
	dst := image.NewRGBA(image.Rect(0, 0, 2, 1))
	if err := f.draw(dst, image.Rect(0, 0, 2, 1)); err != nil {
		t.Fatal(err)
	}
	if r, g, b := rgb(dst.At(1, 0)); r != 255 || g != 0 || b != 0 {
		t.Errorf("pixel 1,0 = %d,%d,%d", r, g, b)
	}
}

func TestShrinkPlacesAMonitorInTheSmallerPicture(t *testing.T) {
	area := image.Rect(0, 0, 3840, 2160)
	got := shrink(image.Rect(1920, 0, 3840, 2160), area, image.Pt(1024, 576))
	if want := image.Rect(512, 0, 1024, 576); got != want {
		t.Errorf("shrink = %v, want %v", got, want)
	}
}

// A 4K frame read whole, and read into a 1024-wide screenshot or a
// 160-wide comparison frame.
func BenchmarkDraw4K(b *testing.B) {
	f := testFrame(3840, 2160)
	for _, size := range []image.Point{{3840, 2160}, {1024, 576}, {160, 90}} {
		b.Run(fmt.Sprintf("%dx%d", size.X, size.Y), func(b *testing.B) {
			for b.Loop() {
				dst := image.NewRGBA(image.Rectangle{Max: size})
				if err := f.draw(dst, dst.Rect); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
