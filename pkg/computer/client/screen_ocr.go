package client

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// noOCR is the error of a screenshot with text on a computer that cannot
// recognize text, as the model reads it.
func noOCR() error {
	return callError(bridge.ErrorFailed, "OCR isn't available on this computer, so a screenshot can't return its text: use read_screen, or read the picture itself.")
}

// recognize reads the text in picture, which shows area of the screen, and
// places each line in full, the full screenshot coordinates are in. The
// lines are at most workspace.ScreenTextLimit bytes of text; note says when
// they were cut or none were found.
func (s *screenControl) recognize(ctx context.Context, picture image.Image, area image.Rectangle, full view) ([]workspace.ScreenTextLine, string, error) {
	started := time.Now()
	found, err := s.desktop.Text.ReadText(ctx, picture)
	steptiming.Since(ctx, "ocr", started)
	if errors.Is(err, desktop.ErrNoOCR) {
		return nil, "", callError(bridge.ErrorFailed, screenError(err).Message+" Use read_screen, or read the picture itself.")
	}
	if err != nil {
		return nil, "", err
	}
	size := picture.Bounds().Size()
	// toScreen maps a picture pixel to the screen point it shows.
	toScreen := func(x, y float64) image.Point {
		return image.Pt(
			area.Min.X+int(math.Round(x*float64(area.Dx())/float64(size.X))),
			area.Min.Y+int(math.Round(y*float64(area.Dy())/float64(size.Y))),
		)
	}
	lines := make([]workspace.ScreenTextLine, 0, len(found))
	used := 0
	for _, line := range found {
		text := cleanText(line.Text)
		if text == "" {
			continue
		}
		if used+len(text) > workspace.ScreenTextLimit {
			return lines, fmt.Sprintf("The text was cut at %d KB: take a screenshot of a region, or scroll, for the rest.", workspace.ScreenTextLimit>>10), nil
		}
		bounds := line.Bounds.Sub(picture.Bounds().Min)
		centre := toScreen(float64(bounds.Min.X+bounds.Max.X)/2, float64(bounds.Min.Y+bounds.Max.Y)/2)
		x, y, ok := full.fromScreen(centre)
		if !ok {
			continue
		}
		used += len(text)
		scale := float64(area.Dx()) / float64(size.X) / full.scale()
		lines = append(lines, workspace.ScreenTextLine{Text: text, X: x, Y: y,
			Width:  max(1, int(math.Round(float64(bounds.Dx())*scale))),
			Height: max(1, int(math.Round(float64(bounds.Dy())*scale)))})
	}
	if len(lines) == 0 {
		return lines, "No text was recognized in the picture.", nil
	}
	return lines, "", nil
}

// recognizedRole is the role of a line of text read_screen recognized in
// a screenshot instead of reading the tree: listed in nodes, with where
// it is, since it may be what to click.
const recognizedRole = "recognized text"

// recognizedNote says read_screen's text came from OCR.
const recognizedNote = "The accessibility tree did not answer in time, so this is the text recognized in a picture of the screen (OCR): " +
	"each node is a line of it, with no role, and the window's elements are not listed."

// recognizedTree is the text recognized in a picture of the display shown
// shows, as a tree of lines placed on the screen, for read_screen when the
// accessibility tree can't be read. The picture is taken at the screen's
// own size, so small text reads well, and never replaces the last full
// screenshot coordinates are in.
func (s *screenControl) recognizedTree(ctx context.Context, shown view) (desktop.Tree, error) {
	started := time.Now()
	picture, err := s.desktop.Screen.Capture(ctx, shown.area, shown.area.Size())
	if err != nil {
		return desktop.Tree{}, err
	}
	steptiming.Since(ctx, "capture", started)
	read := time.Now()
	found, err := s.desktop.Text.ReadText(ctx, picture)
	steptiming.Since(ctx, "ocr", read)
	if errors.Is(err, desktop.ErrNoOCR) {
		return desktop.Tree{}, errAccessSlow
	}
	if err != nil {
		return desktop.Tree{}, err
	}
	bounds, area := picture.Bounds(), shown.area
	toScreen := func(at image.Point) image.Point {
		at = at.Sub(bounds.Min)
		return image.Pt(area.Min.X+at.X*area.Dx()/max(1, bounds.Dx()), area.Min.Y+at.Y*area.Dy()/max(1, bounds.Dy()))
	}
	tree := desktop.Tree{Nodes: make([]desktop.Node, 0, len(found))}
	for _, line := range found {
		if text := cleanText(line.Text); text != "" {
			tree.Nodes = append(tree.Nodes, desktop.Node{Role: recognizedRole, Name: text,
				Bounds: image.Rectangle{Min: toScreen(line.Bounds.Min), Max: toScreen(line.Bounds.Max)}})
		}
	}
	return tree, nil
}
