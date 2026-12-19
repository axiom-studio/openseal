package decider

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Element is something on screen a step may mean: an element of the
// accessibility tree, or a line of text recognized in a screenshot. X and
// Y are its centre in the last full screenshot's pixels, as a click takes
// them.
type Element struct {
	Role string
	Text string
	X, Y int
}

// Label is the element as the decision model reads it.
func (e Element) Label() string {
	return fmt.Sprintf("%s %q at %d, %d", e.Role, clip(e.Text, 120), e.X, e.Y)
}

// Screen is what the decider reads before a step: the screen's text and
// the elements a step may act on.
type Screen struct {
	Text     string
	Elements []Element
}

// textLimit bounds the screen text a decision reads: a few thousand
// tokens keep a decision under a second.
const textLimit = 6000

// screenOfTree is the screen as read_screen reads it: its text and its
// enabled elements that have a name and a place.
func screenOfTree(read workspace.ReadScreenResult) Screen {
	screen := Screen{Text: clip(read.Text, textLimit)}
	for _, node := range read.Nodes {
		text := strings.TrimSpace(node.Name)
		if text == "" {
			text = strings.TrimSpace(node.Value)
		}
		if text == "" || node.X == nil || node.Y == nil || node.Disabled {
			continue
		}
		screen.Elements = append(screen.Elements, Element{Role: node.Role, Text: text, X: *node.X, Y: *node.Y})
	}
	return screen
}

// screenOfLines is the screen as a screenshot's text reads it (OCR): each
// line is an element.
func screenOfLines(lines []workspace.ScreenTextLine) Screen {
	var screen Screen
	var text []string
	for _, line := range lines {
		value := strings.TrimSpace(line.Text)
		if value == "" {
			continue
		}
		text = append(text, value)
		screen.Elements = append(screen.Elements, Element{Role: "text", Text: value, X: line.X, Y: line.Y})
	}
	screen.Text = clip(strings.Join(text, "\n"), textLimit)
	return screen
}

// Exact is the one element target names exactly: its text is target's
// (any case and spacing) and its role is target's. ok is false when none
// or several do: the decision model chooses then.
func (s Screen) Exact(target workspace.Target) (Element, bool) {
	want := fold(target.Text)
	var found []Element
	for _, e := range s.Elements {
		if fold(e.Text) == want && workspace.RoleMatches(e.Role, target.Role) && !samePlace(found, e) {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		return Element{}, false
	}
	return found[0], true
}

// samePlace reports whether e sits where an element of found does (a
// link and the text inside it are one place to click).
func samePlace(found []Element, e Element) bool {
	for _, f := range found {
		if abs(f.X-e.X) <= 4 && abs(f.Y-e.Y) <= 4 {
			return true
		}
	}
	return false
}

// noneChoice is the choice value for "no element fits".
const noneChoice = "none"

// Choices are the elements a target may mean as a choice question's
// values: e1, e2, ... by the element's index, the ones sharing most words
// with the target first when there are more than a question takes, and
// none.
func (s Screen) Choices(target workspace.Target) []llm.DecisionChoiceOption {
	type ranked struct {
		index, score int
	}
	words := strings.Fields(fold(target.Text))
	order := make([]ranked, len(s.Elements))
	for i, e := range s.Elements {
		text := fold(e.Text)
		score := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				score++
			}
		}
		if target.Role != "" && workspace.RoleMatches(e.Role, target.Role) {
			score++
		}
		order[i] = ranked{i, score}
	}
	limit := llm.MaximumDecisionChoices - 1
	if len(order) > limit {
		sort.SliceStable(order, func(i, j int) bool { return order[i].score > order[j].score })
		order = order[:limit]
		sort.Slice(order, func(i, j int) bool { return order[i].index < order[j].index })
	}
	choices := make([]llm.DecisionChoiceOption, 0, len(order)+1)
	for _, r := range order {
		choices = append(choices, llm.DecisionChoiceOption{Value: elementValue(r.index), Description: s.Elements[r.index].Label()})
	}
	return append(choices, llm.DecisionChoiceOption{Value: noneChoice, Description: "No element on the screen is the one meant."})
}

// Element is the element a choice value names.
func (s Screen) Element(value string) (Element, bool) {
	var index int
	if _, err := fmt.Sscanf(value, "e%d", &index); err != nil || index < 1 || index > len(s.Elements) || elementValue(index-1) != value {
		return Element{}, false
	}
	return s.Elements[index-1], true
}

func elementValue(index int) string { return fmt.Sprintf("e%d", index+1) }

// decode reads an action's output as T.
func decode[T any](output map[string]interface{}) (T, error) {
	var out T
	raw, err := json.Marshal(output)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

func fold(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut] + "…"
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
