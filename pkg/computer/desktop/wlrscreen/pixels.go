package wlrscreen

import (
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
)

// wl_shm formats a screencopy buffer may come in: 0 and 1 are wl_shm's
// own codes, the rest DRM fourcc codes.
const (
	formatARGB8888    = 0
	formatXRGB8888    = 1
	formatABGR8888    = 0x34324241 // AB24
	formatXBGR8888    = 0x34324258 // XB24
	formatARGB2101010 = 0x30335241 // AR30
	formatXRGB2101010 = 0x30335258 // XR30
	formatABGR2101010 = 0x30334241 // AB30
	formatXBGR2101010 = 0x30334258 // XB30
)

// supportedFormat reports whether pixels of format can be read.
func supportedFormat(format uint32) bool {
	switch format {
	case formatARGB8888, formatXRGB8888, formatABGR8888, formatXBGR8888,
		formatARGB2101010, formatXRGB2101010, formatABGR2101010, formatXBGR2101010:
		return true
	}
	return false
}

// frame is one monitor's captured buffer as the compositor filled it.
type frame struct {
	data          []byte
	width, height int
	stride        int
	format        uint32
	// transform is the monitor's wl_output transform; yInvert the
	// frame's y_invert flag.
	transform int32
	yInvert   bool
}

// shown is the frame's size as the person sees it: rotated a quarter
// turn, a monitor's width and height swap.
func (f frame) shown() image.Point {
	if f.transform&1 == 1 {
		return image.Pt(f.height, f.width)
	}
	return image.Pt(f.width, f.height)
}

// source is the buffer pixel shown at x,y of the monitor as the person
// sees it (w×h). wl_output's transform is what the compositor applied to
// the picture to fill the buffer: a flip around the vertical axis for the
// flipped ones, then a turn counter-clockwise; this undoes it.
func (f frame) source(x, y, w, h int) (int, int) {
	if f.transform >= 4 {
		x = w - 1 - x
	}
	var bx, by int
	switch f.transform & 3 {
	case 0:
		bx, by = x, y
	case 1:
		bx, by = y, w-1-x
	case 2:
		bx, by = w-1-x, h-1-y
	case 3:
		bx, by = h-1-y, x
	}
	if f.yInvert {
		by = f.height - 1 - by
	}
	return bx, by
}

// pixel reads the buffer pixel at bx,by as 8-bit red, green and blue.
func (f frame) pixel(bx, by int) (r, g, b byte) {
	i := by*f.stride + bx*4
	p := f.data[i : i+4 : i+4]
	switch f.format {
	case formatARGB8888, formatXRGB8888:
		return p[2], p[1], p[0]
	case formatABGR8888, formatXBGR8888:
		return p[0], p[1], p[2]
	}
	word := uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16 | uint32(p[3])<<24
	hi, mid, lo := byte(word>>22), byte(word>>12), byte(word>>2)
	if f.format == formatABGR2101010 || f.format == formatXBGR2101010 {
		return lo, mid, hi
	}
	return hi, mid, lo
}

// draw puts the frame into dst where the monitor lies on the composite:
// at, in composite pixels, stretched to fill it. Only the part inside
// dst's bounds is read, so a region screenshot converts only what it
// shows.
func (f frame) draw(dst *image.RGBA, at image.Rectangle) error {
	if !supportedFormat(f.format) {
		return fmt.Errorf("the compositor sent the screen in a pixel format the bridge cannot read (%#x)", f.format)
	}
	if f.width <= 0 || f.height <= 0 || f.stride < f.width*4 || len(f.data) < f.stride*(f.height-1)+f.width*4 {
		return fmt.Errorf("the compositor sent a malformed screen buffer")
	}
	clip := at.Intersect(dst.Bounds())
	if clip.Empty() || at.Empty() {
		return nil
	}
	shown := f.shown()
	// The common case, one monitor at its own density, upright: rows copy
	// across without any mapping.
	if f.transform == 0 && !f.yInvert && near(at.Dx(), shown.X) && near(at.Dy(), shown.Y) {
		f.copyRows(dst, at, clip)
		return nil
	}
	// Shrunk while it is read (a screenshot smaller than the screen):
	// converting all of a 4K frame first and scaling it after costs more
	// than the copy itself.
	if f.transform == 0 && !f.yInvert && at.Dx() < shown.X && at.Dy() < shown.Y {
		f.shrinkRows(dst, at, clip)
		return nil
	}
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		sy := min(shown.Y-1, (y-at.Min.Y)*shown.Y/at.Dy())
		row := dst.Pix[dst.PixOffset(clip.Min.X, y):]
		for x := clip.Min.X; x < clip.Max.X; x++ {
			sx := min(shown.X-1, (x-at.Min.X)*shown.X/at.Dx())
			r, g, b := f.pixel(f.source(sx, sy, shown.X, shown.Y))
			i := (x - clip.Min.X) * 4
			row[i], row[i+1], row[i+2], row[i+3] = r, g, b, 0xff
		}
	}
	return nil
}

// near is whether a rounded composite size is the frame's own: they may
// differ by a pixel when a fractional scale is rounded.
func near(a, b int) bool { return a-b <= 1 && b-a <= 1 }

// copyRows converts the upright frame pixel for pixel.
func (f frame) copyRows(dst *image.RGBA, at, clip image.Rectangle) {
	inRows(clip, func(y0, y1 int) { f.copyRowRange(dst, at, clip, y0, y1) })
}

func (f frame) copyRowRange(dst *image.RGBA, at, clip image.Rectangle, y0, y1 int) {
	for y := y0; y < y1; y++ {
		by := y - at.Min.Y
		if by >= f.height {
			break
		}
		x0, x1 := clip.Min.X-at.Min.X, min(clip.Max.X-at.Min.X, f.width)
		if x1 <= x0 {
			continue
		}
		src := f.data[by*f.stride+x0*4 : by*f.stride+x1*4]
		out := dst.Pix[dst.PixOffset(clip.Min.X, y):]
		out = out[:len(src)]
		switch f.format {
		case formatARGB8888, formatXRGB8888:
			for i := 0; i < len(src); i += 4 {
				out[i], out[i+1], out[i+2], out[i+3] = src[i+2], src[i+1], src[i], 0xff
			}
		case formatABGR8888, formatXBGR8888:
			for i := 0; i < len(src); i += 4 {
				out[i], out[i+1], out[i+2], out[i+3] = src[i], src[i+1], src[i+2], 0xff
			}
		default:
			for i := 0; i < len(src); i += 4 {
				r, g, b := f.pixel(x0+i/4, by)
				out[i], out[i+1], out[i+2], out[i+3] = r, g, b, 0xff
			}
		}
	}
}

// shrinkSamples bounds the buffer pixels averaged across (and down) one
// pixel of a shrunk picture: a 4K screen at 1024 wide reads every pixel,
// a small comparison frame only a few of each block.
const shrinkSamples = 4

// shrinkRows puts the upright frame into dst shrunk to at: each pixel is
// the mean of up to shrinkSamples × shrinkSamples buffer pixels spread
// over the block it covers, so text and thin lines stay as a box filter
// keeps them.
func (f frame) shrinkRows(dst *image.RGBA, at, clip image.Rectangle) {
	span := func(i, n, of int) (int, int) {
		start := i * of / n
		return start, max(start+1, (i+1)*of/n)
	}
	// Each column's samples, as byte offsets into a buffer row: column i's
	// are offsets[starts[i]:starts[i+1]].
	starts := make([]int, clip.Dx()+1)
	offsets := make([]int, 0, clip.Dx()*shrinkSamples)
	for x := clip.Min.X; x < clip.Max.X; x++ {
		x0, x1 := span(x-at.Min.X, at.Dx(), f.width)
		n := min(x1-x0, shrinkSamples)
		for i := range n {
			offsets = append(offsets, (x0+i*(x1-x0)/n)*4)
		}
		starts[x-clip.Min.X+1] = len(offsets)
	}
	red, blue := 2, 0
	if f.format == formatABGR8888 || f.format == formatXBGR8888 {
		red, blue = 0, 2
	}
	wide := f.format == formatARGB8888 || f.format == formatXRGB8888 || f.format == formatABGR8888 || f.format == formatXBGR8888
	inRows(clip, func(from, to int) {
		rows := make([]int, 0, shrinkSamples)
		for y := from; y < to; y++ {
			y0, y1 := span(y-at.Min.Y, at.Dy(), f.height)
			n := min(y1-y0, shrinkSamples)
			rows = rows[:0]
			for i := range n {
				rows = append(rows, (y0+i*(y1-y0)/n)*f.stride)
			}
			out := dst.Pix[dst.PixOffset(clip.Min.X, y):]
			for i := range clip.Dx() {
				columns := offsets[starts[i]:starts[i+1]]
				var r, g, b uint32
				for _, row := range rows {
					line := f.data[row:]
					for _, offset := range columns {
						if wide {
							p := line[offset : offset+4 : offset+4]
							r += uint32(p[red])
							g += uint32(p[1])
							b += uint32(p[blue])
							continue
						}
						pr, pg, pb := f.pixel(offset/4, row/f.stride)
						r, g, b = r+uint32(pr), g+uint32(pg), b+uint32(pb)
					}
				}
				count := uint32(len(rows) * len(columns))
				o := out[i*4 : i*4+4 : i*4+4]
				o[0], o[1], o[2], o[3] = byte(r/count), byte(g/count), byte(b/count), 0xff
			}
		}
	})
}

// rowsPerWorker is the fewest rows of a picture worth a goroutine.
const rowsPerWorker = 32

// inRows runs convert over clip's rows split across the CPUs: reading a
// 4K frame is about 12 ms on one core, most of a screenshot's capture.
func inRows(clip image.Rectangle, convert func(y0, y1 int)) {
	workers := min(runtime.GOMAXPROCS(0), max(1, clip.Dy()/rowsPerWorker))
	if workers == 1 {
		convert(clip.Min.Y, clip.Max.Y)
		return
	}
	var wg sync.WaitGroup
	for w := range workers {
		y0 := clip.Min.Y + w*clip.Dy()/workers
		y1 := clip.Min.Y + (w+1)*clip.Dy()/workers
		wg.Go(func() { convert(y0, y1) })
	}
	wg.Wait()
}

// monitor is one output of the layout: where it is in logical
// coordinates, and how many buffer pixels it has as the person sees it.
type monitor struct {
	logical image.Rectangle
	pixels  image.Point
}

// composite is how the layout is shown as one picture: its bounding box
// at scale, the densest monitor's pixels per logical pixel, as a portal
// screenshot shows it.
type composite struct {
	whole image.Rectangle
	scale float64
}

func compose(monitors []monitor) composite {
	c := composite{scale: 1}
	for i, m := range monitors {
		if i == 0 {
			c.whole = m.logical
		} else {
			c.whole = c.whole.Union(m.logical)
		}
		if m.logical.Dx() > 0 && m.pixels.X > 0 {
			c.scale = math.Max(c.scale, float64(m.pixels.X)/float64(m.logical.Dx()))
		}
	}
	return c
}

// size is the composite picture's size.
func (c composite) size() image.Point {
	return image.Pt(int(math.Round(float64(c.whole.Dx())*c.scale)), int(math.Round(float64(c.whole.Dy())*c.scale)))
}

// place is where a monitor lies on the composite picture.
func (c composite) place(logical image.Rectangle) image.Rectangle {
	at := func(p image.Point) image.Point {
		return image.Pt(int(math.Round(float64(p.X-c.whole.Min.X)*c.scale)), int(math.Round(float64(p.Y-c.whole.Min.Y)*c.scale)))
	}
	return image.Rectangle{Min: at(logical.Min), Max: at(logical.Max)}
}
