package decider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/remoteloop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// fakeAsker answers each decision with reply and keeps what it was asked.
type fakeAsker struct {
	reply func(req llm.DecisionRequest) *llm.DecisionReply
	asked []llm.DecisionRequest
}

func (a *fakeAsker) Decide(_ context.Context, req llm.DecisionRequest) (*llm.DecisionReply, error) {
	a.asked = append(a.asked, req)
	return a.reply(req), nil
}

func choice(name, value string, confidence float64) llm.DecisionAnswer {
	raw, _ := json.Marshal(value)
	return llm.DecisionAnswer{Type: llm.DecisionChoice, Name: name, Choice: raw, Confidence: &confidence}
}

func predicate(name string, probability float64) llm.DecisionAnswer {
	return llm.DecisionAnswer{Type: llm.DecisionPredicate, Name: name, Probability: probability}
}

// answers answers the questions asked from fixed answers by name.
func answers(fixed ...llm.DecisionAnswer) func(llm.DecisionRequest) *llm.DecisionReply {
	return func(req llm.DecisionRequest) *llm.DecisionReply {
		reply := &llm.DecisionReply{}
		for _, q := range req.Questions {
			for _, a := range fixed {
				if a.Name == q.Name {
					reply.Answers = append(reply.Answers, a)
				}
			}
		}
		return reply
	}
}

// fakeComputer reads a fixed screen and records the acts it ran.
type fakeComputer struct {
	nodes []workspace.ScreenNode
	acts  [][]workspace.ActStep
}

func (c *fakeComputer) run(_ context.Context, action string, input map[string]interface{}) (map[string]interface{}, error) {
	switch action {
	case workspace.OpReadScreen:
		return toMap(workspace.ReadScreenResult{Text: "Settings\nReplies", Nodes: c.nodes})
	case workspace.OpScreenshot:
		return map[string]interface{}{"view": "full", "width": 1024.0}, nil
	case workspace.OpAct:
		in, err := decode[workspace.ActInput](input)
		if err != nil {
			return nil, err
		}
		c.acts = append(c.acts, in.Steps)
		return map[string]interface{}{"success": true, "steps": float64(len(in.Steps))}, nil
	}
	return nil, nil
}

func toMap(v interface{}) (map[string]interface{}, error) {
	raw, _ := json.Marshal(v)
	var out map[string]interface{}
	return out, json.Unmarshal(raw, &out)
}

func node(role, name string, x, y int) workspace.ScreenNode {
	return workspace.ScreenNode{Role: role, Name: name, X: &x, Y: &y}
}

func actInput(steps ...workspace.ActStep) map[string]interface{} {
	out, _ := toMap(workspace.ActInput{Steps: steps})
	return out
}

func newDecider(asker Asker) *Decider {
	return &Decider{Asker: asker, Model: "ollama/clef-2", Provider: models.ModelStepProviderChat}
}

func TestActClicksAnExactTargetWithoutAskingTheModel(t *testing.T) {
	asker := &fakeAsker{reply: answers()}
	computer := &fakeComputer{nodes: []workspace.ScreenNode{node("push button", "Save", 100, 50), node("radio button", "Voice", 300, 200)}}
	out, err := newDecider(asker).Act(context.Background(), computer.run, actInput(
		workspace.ActStep{Op: workspace.OpClick, Target: &workspace.Target{Text: "voice", Role: "radio"}},
		workspace.ActStep{Op: workspace.OpKey, Keys: "enter"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) != 0 {
		t.Fatalf("asked the model %d times for an exact target", len(asker.asked))
	}
	if len(computer.acts) != 2 || *computer.acts[0][0].X != 300 || *computer.acts[0][0].Y != 200 || computer.acts[0][0].Target != nil {
		t.Fatalf("acts %+v; want a click at the element's centre, then the key", computer.acts)
	}
	result, _ := decode[workspace.DesktopActionResult](out)
	if !result.Success || result.Steps != 2 || len(result.Decided) != 1 || result.Decided[0].By != models.DecidedExact || out["view"] != "full" {
		t.Fatalf("result %+v", out)
	}
}

func TestActAsksTheModelForATargetAndChecksTheStepBefore(t *testing.T) {
	asker := &fakeAsker{reply: answers(choice(questionTarget, "e2", 0.97), predicate(questionExpect, 0.95))}
	computer := &fakeComputer{nodes: []workspace.ScreenNode{node("entry", "Search", 10, 10), node("text", "Message #general", 400, 700)}}
	out, err := newDecider(asker).Act(context.Background(), computer.run, actInput(
		workspace.ActStep{Op: workspace.OpKey, Keys: "ctrl+k", Expect: "The general channel is open"},
		workspace.ActStep{Op: workspace.OpType, Text: "hello", Target: &workspace.Target{Text: "message box"}},
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) != 1 || len(asker.asked[0].Questions) != 2 {
		t.Fatalf("asked %+v; want the expect and the target in one decision", asker.asked)
	}
	if len(computer.acts) != 2 || len(computer.acts[1]) != 2 || *computer.acts[1][0].X != 400 || computer.acts[1][1].Text != "hello" {
		t.Fatalf("acts %+v; want a click on the field, then the typing", computer.acts)
	}
	result, _ := decode[workspace.DesktopActionResult](out)
	if !result.Success || len(result.Decided) != 2 || result.Decided[1].By != models.DecidedModel || result.Decided[1].Confidence != 0.97 {
		t.Fatalf("result %+v", result)
	}
}

func TestActStopsAtATargetItIsNotSureOf(t *testing.T) {
	asker := &fakeAsker{reply: answers(choice(questionTarget, "e1", 0.4))}
	computer := &fakeComputer{nodes: []workspace.ScreenNode{node("push button", "Send later", 10, 10)}}
	out, err := newDecider(asker).Act(context.Background(), computer.run, actInput(
		workspace.ActStep{Op: workspace.OpKey, Keys: "tab"},
		workspace.ActStep{Op: workspace.OpClick, Target: &workspace.Target{Text: "Send"}},
		workspace.ActStep{Op: workspace.OpKey, Keys: "enter"},
	))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := decode[workspace.DesktopActionResult](out)
	if result.Success || result.Steps != 1 || len(computer.acts) != 1 || !strings.HasPrefix(result.Error, "Step 2 of 3 (click): the closest element is") || !strings.HasSuffix(result.Error, "Step 1 was done.") {
		t.Fatalf("result %+v, acts %d; want a stop at step 2", result, len(computer.acts))
	}
}

func TestActStopsWhenAStepsExpectIsNotSo(t *testing.T) {
	asker := &fakeAsker{reply: answers(predicate(questionExpect, 0.05))}
	computer := &fakeComputer{}
	out, err := newDecider(asker).Act(context.Background(), computer.run, actInput(
		workspace.ActStep{Op: workspace.OpKey, Keys: "ctrl+,", Expect: "Settings are open"},
		workspace.ActStep{Op: workspace.OpKey, Keys: "tab"},
	))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := decode[workspace.DesktopActionResult](out)
	if result.Success || len(computer.acts) != 1 || !strings.Contains(result.Error, `does not show "Settings are open"`) {
		t.Fatalf("result %+v, acts %d", result, len(computer.acts))
	}
}

func TestActNeverGuessesAConsequentialStepsElement(t *testing.T) {
	asker := &fakeAsker{reply: answers(choice(questionTarget, "e1", 0.99))}
	computer := &fakeComputer{nodes: []workspace.ScreenNode{node("push button", "Send now", 10, 10)}}
	out, err := newDecider(asker).Act(context.Background(), computer.run, actInput(
		workspace.ActStep{Op: workspace.OpClick, Target: &workspace.Target{Text: "Send"}, Consequential: true},
	))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := decode[workspace.DesktopActionResult](out)
	if result.Success || len(computer.acts) != 0 || !strings.Contains(result.Error, "can't be taken back") {
		t.Fatalf("result %+v, acts %d", result, len(computer.acts))
	}
}

func TestActWithNothingToDecideRunsAsItIs(t *testing.T) {
	asker := &fakeAsker{reply: answers()}
	computer := &fakeComputer{}
	if _, err := newDecider(asker).Act(context.Background(), computer.run, actInput(workspace.ActStep{Op: workspace.OpKey, Keys: "enter"}, workspace.ActStep{Op: workspace.OpType, Text: "hi"})); err != nil {
		t.Fatal(err)
	}
	if len(computer.acts) != 1 || len(computer.acts[0]) != 2 || len(asker.asked) != 0 {
		t.Fatalf("acts %+v", computer.acts)
	}
}

func openerFrame(provisional bool) *remoteloop.Frame {
	return &remoteloop.Frame{DecisionModel: "ollama/clef-2", Trigger: remoteloop.Trigger{MessageID: "m1", Provisional: provisional},
		Actions: []remoteloop.ToolAction{{Tool: "computer_launch", Here: true, Action: capability.ModelAction{Action: workspace.OpLaunch}}}}
}

func installed(context.Context) ([]apps.App, error) {
	return []apps.App{{Name: "Spotify", ID: "spotify.desktop"}, {Name: "Firefox", ID: "firefox.desktop", Also: []string{"Web Browser"}}, {Name: "Files"}}, nil
}

func TestOpenerLaunchesTheAppTheRequestNamesAndFinishes(t *testing.T) {
	asker := &fakeAsker{reply: answers(choice(questionApp, "e1", 0.99), predicate(questionOnly, 0.97))}
	opener := &AppOpener{Decider: newDecider(asker), Installed: installed}
	opening := opener.Open(context.Background(), openerFrame(false), "open spotify")
	if opening == nil || !opening.Finish || len(opening.Assistant.ToolCalls) != 1 || opening.Assistant.Decider == nil {
		t.Fatalf("opening %+v", opening)
	}
	call := opening.Assistant.ToolCalls[0]
	if call.Name != "computer_launch" || string(call.Arguments) != `{"app":"Spotify"}` || opening.Assistant.Model != "ollama/clef-2" {
		t.Fatalf("call %+v", call)
	}
	if got := len(asker.asked[0].Questions[0].Choices); got != 2 {
		t.Fatalf("%d choices; want Spotify and none", got)
	}
	if opening := opener.Open(context.Background(), openerFrame(true), "open spotify"); opening == nil || opening.Finish {
		t.Fatalf("a request still being spoken must leave the rest to the model: %+v", opening)
	}
}

func TestOpenerAsksNothingWhenTheRequestNamesNoApp(t *testing.T) {
	asker := &fakeAsker{reply: answers()}
	opener := &AppOpener{Decider: newDecider(asker), Installed: installed}
	if opening := opener.Open(context.Background(), openerFrame(false), "what time is it"); opening != nil || len(asker.asked) != 0 {
		t.Fatalf("opening %+v, asked %d", opening, len(asker.asked))
	}
	if named := Named(mustInstalled(), "open the web browser"); len(named) != 1 || named[0].Name != "Firefox" {
		t.Fatalf("named %+v; want Firefox by what it is", named)
	}
}

func mustInstalled() []apps.App {
	list, _ := installed(context.Background())
	return list
}
