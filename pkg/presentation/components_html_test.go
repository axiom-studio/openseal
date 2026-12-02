package presentation

import (
	"context"
	"strings"
	"testing"
)

const htmlBlock = ":::html{#mortgage title=\"Monthly repayment\" height=420}\n" +
	"<div class=\"calc\">\n```\n:::chart\n</div>\n<script>let x = 1 < 2 && 3 > 2;</script>\n" +
	":::\n"

func TestHTMLBlockBodyIsReadVerbatim(t *testing.T) {
	component := readOne(t, "Here it is.\n\n"+htmlBlock+"\nMove the slider.")
	if component.ID != "mortgage" || component.Title != "Monthly repayment" || component.HTML == nil {
		t.Fatalf("component %+v", component)
	}
	want := "<div class=\"calc\">\n```\n:::chart\n</div>\n<script>let x = 1 < 2 && 3 > 2;</script>"
	if component.HTML.HTML != want || component.HTML.Height != 420 {
		t.Fatalf("html %q height %d", component.HTML.HTML, component.HTML.Height)
	}
}

func TestHTMLBlockNeedsTitleAndBody(t *testing.T) {
	for name, answer := range map[string]string{
		"no title": ":::html{#a}\n<p>x</p>\n:::\n",
		"no body":  ":::html{#a title=T}\n\n:::\n",
	} {
		visual, drops := ReadBlocks(context.Background(), answer, noHost)
		if visual != nil || len(drops) == 0 || !drops[len(drops)-1].Whole {
			t.Errorf("%s: visual %+v drops %+v", name, visual, drops)
		}
	}
}

func TestHTMLHeightIsClamped(t *testing.T) {
	for height, want := range map[string]int{"20": minHTMLHeight, "5000": maxHTMLHeight, "300.4": 300} {
		component := readOne(t, ":::html{title=T height="+height+"}\n<p>x</p>\n:::\n")
		if component.HTML.Height != want {
			t.Errorf("height %s read as %d, want %d", height, component.HTML.Height, want)
		}
	}
}

func TestOversizeHTMLIsDroppedAlone(t *testing.T) {
	big := strings.Repeat("<p>x</p>\n", MaxHTMLBytes/9+1)
	answer := ":::callout{#tip}\nbody: Fine.\n:::\n\n:::html{#big title=Big}\n" + big + ":::\n"
	visual, drops := ReadBlocks(context.Background(), answer, noHost)
	if visual == nil || len(visual.Components) != 1 || visual.Components[0].ID != "tip" {
		t.Fatalf("visual %+v", visual)
	}
	if len(drops) == 0 || drops[0].BlockID != "big" || !drops[0].Whole || !strings.Contains(drops[0].Reason, "200 KB") {
		t.Fatalf("drops %+v", drops)
	}
}

func TestHTMLBlocksShareABudget(t *testing.T) {
	body := strings.Repeat("<p>x</p>\n", (MaxHTMLBytes-1024)/9)
	var answer strings.Builder
	for _, id := range []string{"a", "b", "c"} {
		answer.WriteString(":::html{#" + id + " title=" + id + "}\n" + body + ":::\n\n")
	}
	visual, drops := ReadBlocks(context.Background(), answer.String(), noHost)
	if visual == nil || len(visual.Components) != 2 {
		t.Fatalf("visual %v, drops %+v", visual != nil, drops)
	}
	if len(drops) == 0 || drops[0].BlockID != "c" || !strings.Contains(drops[0].Reason, "400 KB") {
		t.Fatalf("drops %+v", drops)
	}
	encoded, err := Encode(visual.Surface(StateReady))
	if err != nil || len(encoded) > MaxStoredSurfaceBytes {
		t.Fatalf("encoded %d bytes, err %v", len(encoded), err)
	}
	if _, err := Decode(encoded); err != nil {
		t.Fatalf("stored surface does not decode: %v", err)
	}
}

func TestPlainAnswerShowsHTMLTitle(t *testing.T) {
	got := PlainAnswer("Here it is.\n\n" + htmlBlock + "\nMove the slider.")
	if want := "Here it is.\n\n[Monthly repayment]\n\nMove the slider."; got != want {
		t.Fatalf("PlainAnswer = %q, want %q", got, want)
	}
	placed := PlacedAnswer("Here it is.\n\n"+htmlBlock, nil)
	if placed != "Here it is.\n\n::visual{#mortgage title=\"Monthly repayment\"}" {
		t.Fatalf("PlacedAnswer = %q", placed)
	}
	if got := PlainAnswer(placed + "\n\n::visual{#chart-1}"); got != "Here it is.\n\n[Monthly repayment]" {
		t.Fatalf("PlainAnswer(placed) = %q", got)
	}
	visual, drops := ReadBlocks(context.Background(), placed, noHost)
	if visual != nil || len(drops) != 1 || !drops[0].Whole {
		t.Fatalf("a placeholder is still not a block: %+v %+v", visual, drops)
	}
}

func TestHTMLFormatBlockRoundTrips(t *testing.T) {
	component := Component{ID: "calc", Type: "html", Title: "Tip calculator", HTML: &HTML{HTML: "<input id=\"bill\">\n<script>bill.oninput = () => {}</script>", Height: 200}}
	block := FormatBlock(component)
	if !strings.HasPrefix(block, ":::html{#calc title=\"Tip calculator\" height=200}\n<input") {
		t.Fatalf("block %q", block)
	}
	got := readOne(t, block)
	if mustJSON(t, got) != mustJSON(t, component) {
		t.Fatalf("round trip\n got %s\nwant %s", mustJSON(t, got), mustJSON(t, component))
	}
}
