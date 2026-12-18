// Package tesseract recognizes text in screenshots (OCR) on Linux with the
// tesseract command of Tesseract OCR, which the computer must have
// installed: the tesseract-ocr package on Debian and Ubuntu, tesseract and
// tesseract-data-eng on Arch, tesseract on Fedora. The bridge looks for it
// on each call, so installing it later needs no restart. Running the
// command keeps cgo and Tesseract's libraries out of the bridge.
package tesseract

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os/exec"
	"strconv"
	"strings"

	xdraw "golang.org/x/image/draw"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// install says how to get the tesseract command.
const install = "install Tesseract OCR to read text from screenshots: the tesseract-ocr package on Debian and Ubuntu, tesseract and tesseract-data-eng on Arch, tesseract on Fedora"

// Recognition limits.
const (
	// upscaleBelow is the picture size, in pixels, under which it is
	// recognized at twice its size: Tesseract reads text a dozen pixels
	// tall, such as a zoomed region's, far better enlarged.
	upscaleBelow = 2_000_000
	// minConfidence is the mean word confidence (0–100) under which a line
	// is dropped: what Tesseract makes of icons and pictures.
	minConfidence = 40
)

// Reader recognizes text with the tesseract command.
type Reader struct {
	// Languages is tesseract's -l, such as eng or eng+deu; empty uses its
	// default, English.
	Languages string
}

// ReadText recognizes the lines of text in picture, in Tesseract's reading
// order, with their bounds in picture's pixels.
func (r Reader) ReadText(ctx context.Context, picture image.Image) ([]desktop.TextLine, error) {
	command, err := exec.LookPath("tesseract")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", desktop.ErrNoOCR, install)
	}
	bounds := picture.Bounds()
	scale := 1
	if bounds.Dx()*bounds.Dy() < upscaleBelow {
		scale = 2
		enlarged := image.NewRGBA(image.Rect(0, 0, bounds.Dx()*scale, bounds.Dy()*scale))
		xdraw.CatmullRom.Scale(enlarged, enlarged.Bounds(), picture, bounds, xdraw.Src, nil)
		picture = enlarged
	}
	var input bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&input, picture); err != nil {
		return nil, err
	}
	args := []string{"stdin", "stdout", "--psm", "3"}
	if r.Languages != "" {
		args = append(args, "-l", r.Languages)
	}
	run := exec.CommandContext(ctx, command, append(args, "tsv")...)
	var stdout, stderr bytes.Buffer
	run.Stdin, run.Stdout, run.Stderr = &input, &stdout, &stderr
	if err := run.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("recognize text with tesseract: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return parseTSV(&stdout, bounds.Min, scale)
}

// line is a line of words as Tesseract's TSV builds it up.
type line struct {
	words      []string
	bounds     image.Rectangle
	confidence float64
}

// parseTSV reads tesseract's tsv output: one row per word (level 5) with
// its page, block, paragraph and line numbers, box and confidence. Words
// of one line join into a TextLine; boxes are divided by scale and moved
// by origin, back into the picture's pixels.
func parseTSV(tsv *bytes.Buffer, origin image.Point, scale int) ([]desktop.TextLine, error) {
	var (
		order []string
		lines = map[string]*line{}
	)
	scanner := bufio.NewScanner(tsv)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	header := true
	for scanner.Scan() {
		if header {
			header = false
			continue
		}
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) < 12 || fields[0] != "5" {
			continue
		}
		text := strings.TrimSpace(fields[11])
		numbers := make([]int, 10)
		for i := range numbers {
			numbers[i], _ = strconv.Atoi(fields[i])
		}
		confidence, err := strconv.ParseFloat(fields[10], 64)
		if text == "" || err != nil || confidence < 0 {
			continue
		}
		key := strings.Join(fields[1:5], ".")
		box := image.Rect(numbers[6], numbers[7], numbers[6]+numbers[8], numbers[7]+numbers[9])
		current, ok := lines[key]
		if !ok {
			current = &line{bounds: box}
			lines[key] = current
			order = append(order, key)
		}
		current.words = append(current.words, text)
		current.bounds = current.bounds.Union(box)
		current.confidence += confidence
	}
	if err := scanner.Err(); err != nil {
		return nil, errors.New("read tesseract's output: " + err.Error())
	}
	result := make([]desktop.TextLine, 0, len(order))
	for _, key := range order {
		current := lines[key]
		if current.confidence/float64(len(current.words)) < minConfidence {
			continue
		}
		bounds := image.Rect(current.bounds.Min.X/scale, current.bounds.Min.Y/scale,
			(current.bounds.Max.X+scale-1)/scale, (current.bounds.Max.Y+scale-1)/scale).Add(origin)
		result = append(result, desktop.TextLine{Text: strings.Join(current.words, " "), Bounds: bounds})
	}
	return result, nil
}
