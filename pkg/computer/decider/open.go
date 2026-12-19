package decider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/remoteloop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Question names of the first step's decision.
const (
	questionApp  = "app"
	questionOnly = "only"
)

// AppOpener takes a Run's first step when the request starts by opening an
// installed app (remoteloop.Opener): "open Spotify" launches it at once,
// while the person may still be talking, instead of after a model step.
// It asks only when the request names an installed app, by a word of its
// name or of what it is (its generic name, keywords); then the decision
// model picks the app, or none, and says whether opening it is all the
// request asks for.
type AppOpener struct {
	Decider *Decider
	// Installed lists the computer's apps (apps.System.Installed), the
	// ones launch opens.
	Installed func(ctx context.Context) ([]apps.App, error)
}

var _ remoteloop.Opener = (*AppOpener)(nil)

// Open is the first step's launch call, or nil.
func (o *AppOpener) Open(ctx context.Context, frame *remoteloop.Frame, request string) *remoteloop.Opening {
	d := o.Decider
	if !d.Ready() || o.Installed == nil || frame.DecisionModel == "" || strings.TrimSpace(request) == "" {
		return nil
	}
	tool := launchTool(frame)
	if tool == "" {
		return nil
	}
	started := d.now()
	installed, err := o.Installed(ctx)
	if err != nil {
		d.logf("first step: installed apps could not be listed: %v", err)
		return nil
	}
	named := Named(installed, request)
	if len(named) == 0 {
		d.logf("first step: the request names no installed app (%s)", d.now().Sub(started).Round(time.Millisecond))
		return nil
	}
	choices := make([]llm.DecisionChoiceOption, 0, len(named)+1)
	for i, app := range named {
		choices = append(choices, llm.DecisionChoiceOption{Value: elementValue(i), Description: app.Label()})
	}
	choices = append(choices, llm.DecisionChoiceOption{Value: noneChoice, Description: "No app is to be opened first."})
	reply, took, err := d.ask(ctx, "The person asked their computer: "+clip(request, textLimit), []llm.DecisionQuestion{
		{Type: llm.DecisionChoice, Name: questionApp, Choices: choices,
			Instructions: "Which installed app does the person want opened as the first thing they ask for? Answer none when they ask for no app to be opened first."},
		{Type: llm.DecisionPredicate, Name: questionOnly,
			Instructions: "Is opening that app everything the person asks for, with nothing to do in it afterwards?"},
	})
	if err != nil {
		d.logf("first step: decision failed after %s: %v", took.Round(time.Millisecond), err)
		return nil
	}
	value, confidence, ok := reply.Answer(questionApp).Chosen()
	only := reply.Answer(questionOnly)
	d.logf("first step: app %s (%.2f) in %s", value, confidence, took.Round(time.Millisecond))
	if !ok || value == noneChoice || confidence < d.minConfidence() {
		return nil
	}
	index := -1
	for i := range named {
		if elementValue(i) == value {
			index = i
		}
	}
	if index < 0 {
		return nil
	}
	call, err := launchCall(tool, named[index].Name)
	if err != nil {
		return nil
	}
	finish := only != nil && only.Type == llm.DecisionPredicate && only.Probability >= d.minConfidence() && !frame.Trigger.Provisional
	return &remoteloop.Opening{Finish: finish, Assistant: models.AssistantEntry{
		Provider: d.Provider, Model: d.Model, StopReason: models.ModelStopToolCalls, ToolCalls: []models.ModelToolCall{call},
		Usage:   models.ModelStepUsage{InputTokens: reply.Usage.InputTokens, OutputTokens: reply.Usage.OutputTokens},
		Decider: &models.AssistantDecider{By: models.DecidedModel, Confidence: confidence, DurationMS: took.Milliseconds()},
	}}
}

// Named are the installed apps request names: a word of the app's name,
// or of what it is, is a word of the request. Apps listed twice by name
// count once.
func Named(installed []apps.App, request string) []apps.App {
	words := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(request), notWordRune) {
		words[word] = true
	}
	seen := map[string]bool{}
	var named []apps.App
	for _, app := range installed {
		key := strings.ToLower(app.Name)
		if seen[key] || !mentions(words, app) {
			continue
		}
		seen[key] = true
		named = append(named, app)
		if len(named) == llm.MaximumDecisionChoices-1 {
			break
		}
	}
	return named
}

// mentions reports whether words hold a word (of three letters or more)
// of app's name or of what it is.
func mentions(words map[string]bool, app apps.App) bool {
	for _, text := range append([]string{app.Name}, app.Also...) {
		for _, word := range strings.FieldsFunc(strings.ToLower(text), notWordRune) {
			if len([]rune(word)) >= 3 && words[word] {
				return true
			}
		}
	}
	return false
}

func notWordRune(r rune) bool {
	return !(r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r > 0x7f)
}

// launchTool is the frame's tool for launch that the remote runs itself.
func launchTool(frame *remoteloop.Frame) string {
	for _, a := range frame.Actions {
		if a.Here && a.Action.Action == workspace.OpLaunch {
			return a.Tool
		}
	}
	return ""
}

// launchCall is a call of tool opening app by its name.
func launchCall(tool, app string) (models.ModelToolCall, error) {
	arguments, err := json.Marshal(map[string]string{"app": app})
	if err != nil {
		return models.ModelToolCall{}, err
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return models.ModelToolCall{}, err
	}
	return models.ModelToolCall{ID: "decided_" + hex.EncodeToString(id[:]), Name: tool, Arguments: arguments}, nil
}
