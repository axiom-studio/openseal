package decider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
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
//
// It may be asked ahead (Prefetch) as the person's words come in, one
// decision in flight at a time, the newest words cancelling the one
// before; Open uses that answer when it was asked on the same words. A
// first step that worked is remembered by its words (Memory): the same
// request again acts from memory at once and the decision model checks it
// meanwhile; a memory that proves wrong is forgotten.
type AppOpener struct {
	Decider *Decider
	// Installed lists the computer's apps (apps.System.Installed), the
	// ones launch opens.
	Installed func(ctx context.Context) ([]apps.App, error)
	// Memory, when set, keeps the first steps that worked.
	Memory Memory

	mu     sync.Mutex
	asking *asking
	// decided are the openings this opener made, by what they mean to
	// remember once they ran.
	decided map[*remoteloop.Opening]remembering
}

// asking is one first-step decision, on the words of key.
type asking struct {
	key    string
	cancel context.CancelFunc
	done   chan struct{}
	answer firstAnswer
}

// firstAnswer is the decision model's first-step answer: the app (nil
// for none, or when the request names no app) and the probability that
// opening it is all that is asked.
type firstAnswer struct {
	app        *apps.App
	confidence float64
	only       float64
	usage      llm.DecisionUsage
	took       time.Duration
}

// remembering is what an opening means to Memory once it ran.
type remembering struct {
	key        string
	remembered Remembered
	fromMemory bool
}

// askTimeout bounds a decision asked ahead, with no Run waiting on it.
const askTimeout = 10 * time.Second

var _ remoteloop.Opener = (*AppOpener)(nil)

// Prefetch asks the first-step question on words now, unless it is being
// or was asked on the same words; a decision still asked on older words
// is cancelled.
func (o *AppOpener) Prefetch(words string) {
	if o == nil || o.Decider == nil || o.Decider.Asker == nil || o.Installed == nil {
		return
	}
	o.ask(RequestKey(words), words)
}

// ask is the decision on key, started now unless it is the one in flight
// or done.
func (o *AppOpener) ask(key, words string) *asking {
	if key == "" {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.asking != nil && o.asking.key == key {
		return o.asking
	}
	if o.asking != nil {
		o.asking.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), askTimeout)
	a := &asking{key: key, cancel: cancel, done: make(chan struct{})}
	o.asking = a
	go func() {
		defer close(a.done)
		defer cancel()
		a.answer = o.decide(ctx, words)
	}()
	return a
}

// decide asks the decision model which named app the request opens first.
func (o *AppOpener) decide(ctx context.Context, request string) firstAnswer {
	d := o.Decider
	started := d.now()
	installed, err := o.Installed(ctx)
	if err != nil {
		d.logf("first step: installed apps could not be listed: %v", err)
		return firstAnswer{}
	}
	named := Named(installed, request)
	if len(named) == 0 {
		d.logf("first step: the request names no installed app (%s)", d.now().Sub(started).Round(time.Millisecond))
		return firstAnswer{}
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
		if ctx.Err() == nil {
			d.logf("first step: decision failed after %s: %v", took.Round(time.Millisecond), err)
		}
		return firstAnswer{took: took}
	}
	answer := firstAnswer{took: took, usage: reply.Usage}
	value, confidence, ok := reply.Answer(questionApp).Chosen()
	if only := reply.Answer(questionOnly); only != nil && only.Type == llm.DecisionPredicate {
		answer.only = only.Probability
	}
	d.logf("first step: app %s (%.2f), only %.2f, in %s", value, confidence, answer.only, took.Round(time.Millisecond))
	for i := range named {
		if ok && elementValue(i) == value {
			answer.app, answer.confidence = &named[i], confidence
		}
	}
	return answer
}

// Open is the first step's launch call, or nil.
func (o *AppOpener) Open(ctx context.Context, frame *remoteloop.Frame, request string) *remoteloop.Opening {
	d := o.Decider
	if !d.Ready() || o.Installed == nil || frame.DecisionModel == "" || strings.TrimSpace(request) == "" {
		return nil
	}
	tool := launchTool(frame)
	key := RequestKey(request)
	if tool == "" || key == "" {
		return nil
	}
	started := d.now()
	if o.Memory != nil {
		if remembered, ok := o.Memory.Recall(key); ok {
			opening := o.opening(frame, tool, remembered.App, models.AssistantDecider{By: models.DecidedRemembered}, llm.DecisionUsage{}, remembered.Only, request)
			if opening != nil {
				d.logf("first step: %q remembered as %s (%s)", key, remembered.App, d.now().Sub(started).Round(time.Millisecond))
				o.keep(opening, remembering{key: key, remembered: remembered, fromMemory: true})
				go o.check(key, request, remembered)
				return opening
			}
		}
	}
	a := o.ask(key, request)
	// Newer words heard meanwhile (Prefetch) replace the decision: the
	// step follows the freshest one.
	for {
		select {
		case <-a.done:
		case <-ctx.Done():
			return nil
		}
		o.mu.Lock()
		latest := o.asking
		o.mu.Unlock()
		if latest == a {
			break
		}
		a = latest
	}
	answer := a.answer
	d.logf("first step: answer for %q ready %s after the step began", key, d.now().Sub(started).Round(time.Millisecond))
	if answer.app == nil || answer.confidence < d.minConfidence() {
		return nil
	}
	only := answer.only >= d.minConfidence()
	opening := o.opening(frame, tool, answer.app.Name, models.AssistantDecider{By: models.DecidedModel, Confidence: answer.confidence, DurationMS: answer.took.Milliseconds()},
		answer.usage, only, request)
	if opening != nil {
		o.keep(opening, remembering{key: a.key, remembered: Remembered{App: answer.app.Name, Only: only}})
	}
	return opening
}

// opening is the first step opening app, decided as decider says.
func (o *AppOpener) opening(frame *remoteloop.Frame, tool, app string, decider models.AssistantDecider, usage llm.DecisionUsage, only bool, request string) *remoteloop.Opening {
	call, err := launchCall(tool, app)
	if err != nil {
		return nil
	}
	return &remoteloop.Opening{Request: request, Finish: only && !frame.Trigger.Provisional, Assistant: models.AssistantEntry{
		Provider: o.Decider.Provider, Model: frame.DecisionModel, StopReason: models.ModelStopToolCalls, ToolCalls: []models.ModelToolCall{call},
		Usage:   models.ModelStepUsage{InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens},
		Decider: &decider,
	}}
}

func (o *AppOpener) keep(opening *remoteloop.Opening, r remembering) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.decided == nil {
		o.decided = map[*remoteloop.Opening]remembering{}
	}
	o.decided[opening] = r
}

// check asks the decision model about a request answered from memory, and
// forgets the memory when the model is sure of something else.
func (o *AppOpener) check(key, request string, remembered Remembered) {
	a := o.ask(key, request)
	if a == nil {
		return
	}
	<-a.done
	answer := a.answer
	d := o.Decider
	switch {
	case answer.took == 0 && answer.app == nil:
		// The request names no installed app any more (it was removed).
		o.Memory.Forget(key)
	case answer.app != nil && answer.confidence >= d.minConfidence() && !strings.EqualFold(answer.app.Name, remembered.App):
		d.logf("first step: %q is %s now, not the remembered %s; forgotten", key, answer.app.Name, remembered.App)
		o.Memory.Forget(key)
	}
}

// Settled remembers a first step that ran well and forgets a remembered one
// that did not.
func (o *AppOpener) Settled(opening *remoteloop.Opening, ranWell bool) {
	o.mu.Lock()
	r, ok := o.decided[opening]
	delete(o.decided, opening)
	o.mu.Unlock()
	if !ok || o.Memory == nil {
		return
	}
	switch {
	case ranWell && !r.fromMemory:
		o.Memory.Remember(r.key, r.remembered)
	case !ranWell && r.fromMemory:
		o.Decider.logf("first step: remembered %q did not work; forgotten", r.key)
		o.Memory.Forget(r.key)
	}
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
