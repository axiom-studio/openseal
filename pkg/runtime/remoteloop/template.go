package remoteloop

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Template is what a remote keeps of a chat to start the chat's next Run
// itself, before the host has made it: the frame of the last Run it ran
// there, as the host offered it, and the steps it ran under that frame, as
// the host keeps them. The host rendered the frame, so the next frame is
// the host's own rendering carried forward by what the remote knows for
// certain: its own steps, and the person's next message.
type Template struct {
	Frame Frame  `json:"frame"`
	Steps []Step `json:"steps"`
}

// ErrNoTemplate is a template the next Run can't be predicted from: its Run
// did not end on the remote with a step of its own (done, or a final reply),
// so the host may have added entries the remote can't know.
var ErrNoTemplate = errors.New("the chat's last run did not end on this computer")

// Command is the person's next message in a template's chat and the ids
// the remote picked for it: the message id is the remote's reservation
// (Reservation), the Run id derives from it (conversation.MessageRunID) and
// the lease id is the remote's own.
type Command struct {
	RunID   string
	LeaseID string
	Message conversation.NextMessage
}

// speculativeStep names the first step of a predicted frame until the host
// admits it: the host's step row gets its id only once the Run starts.
const speculativeStep = "speculative"

// Next is the frame of the Run that answers cmd, as the host will render it
// when nothing changed since the template's Run: the template's path, that
// Run's steps as the host kept them, the next Run's head
// (conversation.NextRunHead) and the binding's history window.
// ErrNoTemplate when the template can't predict it.
func (t *Template) Next(ctx context.Context, cmd Command, now time.Time) (*Frame, error) {
	if t == nil || len(t.Steps) == 0 {
		return nil, ErrNoTemplate
	}
	last := t.Steps[len(t.Steps)-1]
	if !last.Done && !last.Final() {
		return nil, ErrNoTemplate
	}
	if strings.TrimSpace(cmd.RunID) == "" || strings.TrimSpace(cmd.LeaseID) == "" || strings.TrimSpace(cmd.Message.ID) == "" {
		return nil, errors.New("a predicted run needs its run, lease and message ids")
	}
	prev := t.Frame
	if err := prev.Validate(); err != nil {
		return nil, err
	}
	local := newSession(&prev)
	for i := range t.Steps {
		step := t.Steps[i]
		if step.Handback || !step.Complete() {
			return nil, ErrNoTemplate
		}
		if err := local.observe(&step, now); err != nil {
			return nil, err
		}
		if err := local.steer(&step); err != nil {
			return nil, err
		}
		if err := local.apply(ctx, &step, now); err != nil {
			return nil, err
		}
	}
	head, err := conversation.NextRunHead(prevHead(&prev), local.path.Session, cmd.RunID, 1, cmd.Message)
	if errors.Is(err, conversation.ErrUnknownHead) {
		return nil, ErrNoTemplate
	}
	if err != nil {
		return nil, err
	}
	local.mu.Lock()
	err = local.appendLocked(head)
	path := local.path
	calls := make([]*models.ActionCall, 0, len(local.calls))
	for _, call := range local.calls {
		calls = append(calls, call)
	}
	local.mu.Unlock()
	if err != nil {
		return nil, err
	}
	window := modelstep.HistoryLastMessages(path, prev.HistoryMessages)
	next := prev
	next.RunID, next.LeaseID, next.StepID, next.FirstStep = cmd.RunID, cmd.LeaseID, speculativeStep, 1
	next.Trigger = Trigger{MessageID: cmd.Message.ID, Provisional: cmd.Message.Provisional}
	next.Request.RunID, next.Request.StepID, next.Request.Attempt, next.Request.Entries = cmd.RunID, "", 0, nil
	next.Path = PathOf(window)
	next.ActionCalls = calls
	return &next, nil
}

// prevHead is the head of frame's Run: its run context and the message it
// answers, as the host wrote them at the Run's start.
func prevHead(frame *Frame) []*models.SessionEntry {
	var head []*models.SessionEntry
	for _, entry := range frame.Path.Entries {
		if entry == nil || entry.RunID != frame.RunID {
			continue
		}
		switch {
		case entry.Type == models.SessionEntryNote && entry.Note != nil && entry.Note.Kind == models.NoteRunContext,
			entry.Type == models.SessionEntryUser && entry.User != nil && entry.User.Origin == models.UserEntryChannelMessage && entry.User.MessageID == frame.Trigger.MessageID:
			head = append(head, entry)
		}
	}
	return head
}
