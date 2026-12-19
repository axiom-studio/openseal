// Package decider makes the small decisions of a Run's steps on the
// person's computer without a model step: which element a planned step
// means and whether a step worked, and whether the request starts by
// opening an installed app. It looks first for an exact answer on the
// screen (an element whose text and role are the step's target), and only
// then asks a decision model one question batch through the Decisions API
// (llm.DecisionClient), about a second. Whatever it is not sure of goes
// back to the Run's model (the planner) with what happened.
package decider

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
)

// Asker answers decision questions (llm.DecisionClient).
type Asker interface {
	Decide(ctx context.Context, req llm.DecisionRequest) (*llm.DecisionReply, error)
}

// Run runs one of the computer's actions as the Run's steps do and returns
// its output.
type Run func(ctx context.Context, action string, input map[string]interface{}) (map[string]interface{}, error)

// DefaultMinConfidence is the confidence a decision needs to be acted on.
const DefaultMinConfidence = 0.85

// Decider decides with Model through Asker.
type Decider struct {
	Asker Asker
	// Model is the decision model (Frame.DecisionModel).
	Model string
	// Provider is the API the Run's model steps are rendered for; a step
	// the decider takes names it, so the steps after render as the
	// model's own would.
	Provider models.ModelStepProvider
	// MinConfidence is the confidence a decision needs; 0 is
	// DefaultMinConfidence.
	MinConfidence float64
	// Log takes a line per decision with how long it took.
	Log io.Writer
	Now func() time.Time
}

// Ready reports whether the decider can ask its model.
func (d *Decider) Ready() bool {
	return d != nil && d.Asker != nil && d.Model != "" && d.Provider.Valid()
}

func (d *Decider) minConfidence() float64 {
	if d.MinConfidence > 0 {
		return d.MinConfidence
	}
	return DefaultMinConfidence
}

// ask asks questions about input and returns the reply and how long it
// took.
func (d *Decider) ask(ctx context.Context, input string, questions []llm.DecisionQuestion) (*llm.DecisionReply, time.Duration, error) {
	started := d.now()
	reply, err := d.Asker.Decide(ctx, llm.DecisionRequest{Model: d.Model, Input: input, Questions: questions})
	return reply, d.now().Sub(started), err
}

func (d *Decider) logf(format string, args ...interface{}) {
	if d.Log != nil {
		fmt.Fprintf(d.Log, "decider: "+format+"\n", args...)
	}
}

func (d *Decider) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}
