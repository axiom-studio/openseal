package wlrinput

import (
	"errors"
	"fmt"
	"image"
	"math"
)

// output is one monitor of the compositor's layout, in logical
// coordinates (what xdg-output reports: position and size after scale
// and transform).
type output struct {
	name   string
	bounds image.Rectangle
}

// layoutBounds is the smallest rectangle holding every output.
func layoutBounds(outputs []output) image.Rectangle {
	var whole image.Rectangle
	for _, out := range outputs {
		whole = whole.Union(out.bounds)
	}
	return whole
}

// target is where the pointer goes: an output, and a position on it in
// sixteenths of a logical pixel, so fractional scales lose nothing.
type target struct {
	output int
	x, y   uint32
	extent image.Point
}

// subpixel is how finely a position on an output is given.
const subpixel = 16

// place maps a point of the screen coordinates the screenshots use onto
// the outputs. The screenshot backend shows the whole layout as one
// display (a portal screenshot composites every output at one scale), so
// screen, the union of the displays it reports, stands for the layout's
// bounding box, stretched evenly.
func place(at image.Point, screen image.Rectangle, outputs []output) (target, error) {
	if screen.Empty() {
		return target{}, errors.New("the screen has no size yet; take a screenshot first")
	}
	whole := layoutBounds(outputs)
	if whole.Empty() {
		return target{}, errors.New("the compositor reports no monitor")
	}
	shown := float64(screen.Dx()) / float64(screen.Dy())
	laid := float64(whole.Dx()) / float64(whole.Dy())
	if math.Abs(shown-laid) > 0.02*laid {
		return target{}, fmt.Errorf("the screenshot (%d×%d) does not cover the monitors as they are laid out (%d×%d); take a new screenshot",
			screen.Dx(), screen.Dy(), whole.Dx(), whole.Dy())
	}
	// The centre of the screen pixel, in the layout.
	lx := float64(whole.Min.X) + (float64(at.X-screen.Min.X)+0.5)*float64(whole.Dx())/float64(screen.Dx())
	ly := float64(whole.Min.Y) + (float64(at.Y-screen.Min.Y)+0.5)*float64(whole.Dy())/float64(screen.Dy())
	logical := image.Pt(int(math.Floor(lx)), int(math.Floor(ly)))
	for i, out := range outputs {
		if !logical.In(out.bounds) {
			continue
		}
		return target{
			output: i,
			x:      uint32(math.Round((lx - float64(out.bounds.Min.X)) * subpixel)),
			y:      uint32(math.Round((ly - float64(out.bounds.Min.Y)) * subpixel)),
			extent: out.bounds.Size().Mul(subpixel),
		}, nil
	}
	return target{}, fmt.Errorf("%d,%d is between monitors, where the pointer cannot go", at.X, at.Y)
}

// relative is t's position within the whole layout's bounding box, for a
// virtual pointer bound to no output.
func (t target) relative(outputs []output) target {
	whole := layoutBounds(outputs)
	offset := outputs[t.output].bounds.Min.Sub(whole.Min).Mul(subpixel)
	return target{output: -1, x: t.x + uint32(offset.X), y: t.y + uint32(offset.Y), extent: whole.Size().Mul(subpixel)}
}
