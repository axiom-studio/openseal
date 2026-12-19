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
