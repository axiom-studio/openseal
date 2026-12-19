package client

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// read_screen's text is the screen as a person reads it: every element's
// text in tree order, which is reading order within a pane (a chat list,
// then the open chat), one line each. Sorting by position would interleave
// side-by-side panes. A line an enclosing element already said is left
// out: a list item's or a paragraph's text often repeats its children's.

// plainTextRoles are the roles (compacted, without macOS's AX prefix) of
// elements that only show text. They are read in text and left out of
// nodes, which list what can be acted on.
var plainTextRoles = map[string]bool{
	"statictext": true, "static": true, "text": true, "label": true, "paragraph": true,
	"heading": true, "caption": true, "section": true, "textleaf": true,
}

// windowRoles are the roles of a window or app, which head a group of lines.
var windowRoles = map[string]bool{"frame": true, "window": true, "dialog": true, "application": true}

func normalRole(role string) string { return strings.TrimPrefix(workspace.CompactRole(role), "ax") }

// plainText reports whether a node only shows text: read in text, not
// listed in nodes. A focused one is listed, since it takes typing.
func plainText(n desktop.Node) bool { return plainTextRoles[normalRole(n.Role)] && !n.Focused }

// screenText is the text of tree as read_screen returns it, at most limit
// bytes; cut says it stopped there. lines counts the lines below the
// headings: none means the tree shows no text.
func screenText(tree desktop.Tree, shown view, limit int) (text string, lines int, cut bool) {
	var out strings.Builder
	write := func(line string) bool {
		if out.Len()+len(line)+1 > limit {
			return false
		}
		out.WriteString(line)
		out.WriteByte('\n')
		return true
	}
	window := cleanText(tree.Window)
	if title := joinTitle(cleanText(tree.App), window); title != "" {
		write("# " + title)
	}
	type said struct {
		depth int
		text  string
	}
	var enclosing []said
	last := ""
	for _, n := range tree.Nodes {
		for len(enclosing) > 0 && enclosing[len(enclosing)-1].depth >= n.Depth {
			enclosing = enclosing[:len(enclosing)-1]
		}
		line := nodeText(n)
		if line == "" {
			continue
		}
		if windowRoles[normalRole(n.Role)] {
			if line != window {
				if !write("# " + line) {
					return out.String(), lines, true
				}
			}
			last = ""
			continue
		}
		repeated := line == last
		for _, outer := range enclosing {
			repeated = repeated || strings.Contains(outer.text, line)
		}
		enclosing = append(enclosing, said{depth: n.Depth, text: line})
		if repeated {
			continue
		}
		last = line
		if !n.Bounds.Empty() {
			centre := n.Bounds.Min.Add(n.Bounds.Size().Div(2))
			if x, y, ok := shown.fromScreen(centre); ok {
				line += fmt.Sprintf(" @%d,%d", x, y)
			}
		}
		if !write(line) {
			return out.String(), lines, true
		}
		lines++
	}
	return out.String(), lines, false
}

// joinTitle is "App — Window", or whichever of them there is.
func joinTitle(app, window string) string {
	switch {
	case app == "" || app == window:
		return window
	case window == "":
		return app
	}
	return app + " — " + window
}

// nodeText is what an element says: its name, its value, or both when they
// differ (a field's label and what is in it).
func nodeText(n desktop.Node) string {
	name, value := cleanText(n.Name), cleanText(n.Value)
	switch {
	case value == "" || value == name:
		return name
	case name == "" || strings.Contains(value, name):
		return value
	}
	return clipTo(name+": "+value, workspace.ScreenLineBytes)
}

// cleanText is text on one line, without the object replacement characters
// AT-SPI puts where a child element sits in its parent's text, at most
// workspace.ScreenLineBytes.
func cleanText(text string) string {
	text = strings.ReplaceAll(text, "￼", " ")
	return clipTo(strings.Join(strings.Fields(text), " "), workspace.ScreenLineBytes)
}

// clipTo trims text to at most limit bytes on a character boundary.
func clipTo(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

// screenNote says what read_screen left out, or that the window shows no
// text this way; "" when nothing needs saying.
func screenNote(tree desktop.Tree, lines int, cut bool) string {
	var notes []string
	if cut {
		notes = append(notes, fmt.Sprintf("The text was cut at %d KB: scroll and read_screen again for the rest.", workspace.ScreenTextLimit>>10))
	}
	if tree.Truncated {
		notes = append(notes, fmt.Sprintf("Only the first %d elements were read: read again with a larger maxNodes (at most %d), or scroll and read again.",
			len(tree.Nodes), workspace.MaximumScreenNodes))
	}
	if lines == 0 {
		notes = append(notes, "The window shows no text in its accessibility tree: take a screenshot with text true to read it.")
	}
	return strings.Join(notes, " ")
}
