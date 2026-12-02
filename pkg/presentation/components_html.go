package presentation

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// HTML is a bespoke visual no other type can show (an interactive
// calculator, a custom diagram): self-contained HTML the client draws in a
// sandboxed frame with no network. The block body is the HTML, verbatim.
// Admission does not sanitize it: the frame isolates it.
type HTML struct {
	HTML string `json:"html"`
	// Height is the frame's first and smallest height in pixels; the client
	// grows it to the content.
	Height int `json:"height,omitempty"`
}

// HTML limits, in bytes of the body as written.
const (
	MaxHTMLBytes      = 200 * 1024
	MaxHTMLTotalBytes = 2 * MaxHTMLBytes
	minHTMLHeight     = 80
	maxHTMLHeight     = 1200
)

const (
	ruleHTMLSize  = "the html is at most 200 KB"
	ruleHTMLTotal = "the html blocks of one answer hold at most 400 KB together"
)

func htmlSchema() map[string]interface{} {
	return objectOf([]interface{}{"html"}, map[string]interface{}{
		"html":   describe(filledText(), "Self-contained HTML with inline CSS and JS."),
		"height": describe(integer(minHTMLHeight, maxHTMLHeight), "First height in px; it grows to the content."),
	})
}

func validateHTML(_ *validator, c Component, path string) error {
	if size := len(c.HTML.HTML); size > MaxHTMLBytes {
		return fmt.Errorf("%s.html is %d KB; the limit is %d KB", path, size/1024, MaxHTMLBytes/1024)
	}
	return nil
}

// coerceHTMLHeight reads the height hint leniently: a number outside the
// range is clamped into it, since a hint is no reason to lose the block.
func coerceHTMLHeight(payload map[string]interface{}) {
	var height float64
	switch value := payload["height"].(type) {
	case json.Number:
		height, _ = value.Float64()
	case float64:
		height = value
	case string:
		parsed, ok := parseNumber(value)
		if !ok {
			return
		}
		height = parsed
	default:
		return
	}
	height = math.Max(minHTMLHeight, math.Min(maxHTMLHeight, math.Round(height)))
	payload["height"] = json.Number(strconv.Itoa(int(height)))
}

// encodedHTMLBytes is the size of an html body as a stored surface's JSON
// holds it, without its quotes.
func encodedHTMLBytes(body string) int {
	encoded, err := encodeJSON(body)
	if err != nil {
		return len(body)
	}
	return len(encoded) - 2
}
