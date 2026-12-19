package client

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// maxCandidatesListed bounds the elements an ambiguous target lists.
const maxCandidatesListed = 5

// checkTarget refuses a target no element could match.
func checkTarget(target workspace.Target) error {
	if strings.TrimSpace(target.Text) == "" {
		return callError(bridge.ErrorFailed, "target's text is required: what the element says, such as Save.")
	}
	if len(target.Text) > workspace.ScreenTextBytes || len(target.Role) > workspace.MaximumTargetRole {
		return callError(bridge.ErrorFailed, fmt.Sprintf("target's text may be at most %d bytes and its role %d.", workspace.ScreenTextBytes, workspace.MaximumTargetRole))
	}
	return nil
}

// candidate is an element a target may mean.
type candidate struct {
	node desktop.Node
	// exact is a name or value equal to the text, not only containing it;
	// focused is in the focused window.
	exact, focused bool
}

func (c candidate) centre() image.Point { return c.node.Bounds.Min.Add(c.node.Bounds.Size().Div(2)) }

// placed is whether the tree says where the element is.
func (c candidate) placed() bool { return !c.node.Bounds.Empty() }

func (c candidate) area() int { return c.node.Bounds.Dx() * c.node.Bounds.Dy() }

// label is the element as the model reads it: its role, its text and
// where it is in the last full screenshot's pixels.
func (c candidate) label(shown view) string {
	text := c.node.Name
	if strings.TrimSpace(text) == "" {
		text = c.node.Value
	}
	label := fmt.Sprintf("%s %q", c.node.Role, clip(text))
	if x, y, ok := shown.fromScreen(c.centre()); ok && c.placed() {
		label += fmt.Sprintf(" at %d, %d", x, y)
	}
	return label
}

// locate finds the element target names on the display the last full
// screenshot shows, reading the focused window's tree first and every
// window's when that has none: the best match, exact before containing,
// focused window before others, and its label. It fails when the tree
// can't be read, when nothing matches, when the best matches are several
// separate elements, listing them, and when matches have no position and
// this computer can't act on elements without one.
func (s *screenControl) locate(ctx context.Context, target workspace.Target) (candidate, string, error) {
	if err := checkTarget(target); err != nil {
		return candidate{}, "", err
	}
	if s.desktop.Reader == nil {
		return candidate{}, "", callError(bridge.ErrorFailed, "This computer exposes no accessibility tree, so elements can't be found by name; click x and y from a screenshot instead.")
	}
	shown, err := s.current(ctx)
	if err != nil {
		return candidate{}, "", err
	}
	focused, focusErr := s.tree(ctx, false, workspace.MaximumScreenNodes)
	if errors.Is(focusErr, errAccessSlow) {
		return candidate{}, "", callError(bridge.ErrorFailed, "Elements can't be found by name right now: "+errAccessSlow.Error()+
			". Take a screenshot (with text true to read it) and click x and y.")
	}
	matches, unplaced := matching(focused, target, shown.area, true)
	if len(matches) == 0 {
		every, err := s.tree(ctx, true, workspace.MaximumScreenNodes)
		if err != nil && focusErr != nil {
			return candidate{}, "", focusErr
		}
		if err == nil {
			more, moreUnplaced := matching(every, target, shown.area, false)
			matches, unplaced = more, append(unplaced, moreUnplaced...)
		}
	}
	// An element the tree can't place can still be pressed or typed into
	// through accessibility (GNOME and KDE on Wayland place none).
	if len(matches) == 0 && s.desktop.Elements != nil {
		matches = unplaced
		unplaced = nil
	}
	if len(matches) == 0 {
		if len(unplaced) > 0 {
			return candidate{}, "", callError(bridge.ErrorFailed, fmt.Sprintf("Found %s, but this computer can't tell where it is on the screen; click x and y from a screenshot instead.", described(target)))
		}
		return candidate{}, "", callError(bridge.ErrorFailed, fmt.Sprintf("No element on the screen shows %s. Check the text in a screenshot or read_screen, or click x and y.", described(target)))
	}
	best := bestMatches(matches)
	enabled := best[:0:0]
	for _, c := range best {
		if !c.node.Disabled {
			enabled = append(enabled, c)
		}
	}
	if len(enabled) == 0 {
		return candidate{}, "", callError(bridge.ErrorFailed, fmt.Sprintf("%s is disabled, so clicking it would do nothing.", strings.ToUpper(best[0].label(shown)[:1])+best[0].label(shown)[1:]))
	}
	if len(enabled) > 1 {
		listed := make([]string, 0, maxCandidatesListed)
		for _, c := range enabled[:min(len(enabled), maxCandidatesListed)] {
			listed = append(listed, c.label(shown))
		}
		more := ""
		if len(enabled) > maxCandidatesListed {
			more = fmt.Sprintf(" and %d more", len(enabled)-maxCandidatesListed)
		}
		return candidate{}, "", callError(bridge.ErrorFailed, fmt.Sprintf("%d elements show %s: %s%s. Add role or more of the text to pick one, or click x and y.",
			len(enabled), described(target), strings.Join(listed, "; "), more))
	}
	return enabled[0], enabled[0].label(shown), nil
}

// described is a target as the model wrote it.
func described(target workspace.Target) string {
	if target.Role == "" {
		return fmt.Sprintf("%q", target.Text)
	}
	return fmt.Sprintf("%q (%s)", target.Text, target.Role)
}

// matching are the elements of tree that target names whose centre is on
// display, and those that matched but have no position.
func matching(tree desktop.Tree, target workspace.Target, display image.Rectangle, focused bool) (found, unplaced []candidate) {
	text := strings.ToLower(strings.TrimSpace(target.Text))
	for _, node := range tree.Nodes {
		if !workspace.RoleMatches(node.Role, target.Role) {
			continue
		}
		name, value := strings.ToLower(strings.TrimSpace(node.Name)), strings.ToLower(strings.TrimSpace(node.Value))
		exact := name == text || value == text
		if !exact && !strings.Contains(name, text) && !strings.Contains(value, text) {
			continue
		}
		c := candidate{node: node, exact: exact, focused: focused}
		if node.Bounds.Empty() {
			unplaced = append(unplaced, c)
			continue
		}
		if !c.centre().In(display) {
			continue
		}
		found = append(found, c)
	}
	return found, unplaced
}

// bestMatches are the matches of the best kind (exact before containing),
// with elements nested in one another counted once: a link and the text
// inside it are one place to click, the smallest.
func bestMatches(matches []candidate) []candidate {
	anyExact := false
	for _, c := range matches {
		anyExact = anyExact || c.exact
	}
	var best []candidate
	for _, c := range matches {
		if c.exact == anyExact {
			best = append(best, c)
		}
	}
	sort.SliceStable(best, func(i, j int) bool { return best[i].area() < best[j].area() })
	kept := best[:0:0]
	for _, c := range best {
		nested := false
		for _, k := range kept {
			if k.centre().In(c.node.Bounds) || c.centre().In(k.node.Bounds) {
				nested = true
				break
			}
		}
		if !nested {
			kept = append(kept, c)
		}
	}
	return kept
}

// targetText is a short form of a target for summaries.
func targetText(target workspace.Target) string {
	text := strings.TrimSpace(target.Text)
	if utf8.RuneCountInString(text) > 60 {
		text = string([]rune(text)[:59]) + "…"
	}
	return fmt.Sprintf("%q", text)
}
