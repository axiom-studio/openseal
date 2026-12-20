package conversation

import (
	"errors"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// MessageRunID is the id of the Run that a message of conversationID
// starts: a chat Run is idempotent by the message it answers
// (AgentRunRequest), so whoever picks a message's id knows its Run's id
// before the host creates it.
func MessageRunID(scope models.Scope, conversationID, messageID string) string {
	return agentrun.RunIDForIdempotencyKey(scope, conversationRunIdempotencyKey(scope, conversationID, messageID))
}

// NextMessage is a person's next message in a chat, as a remote that
// predicts the Run answering it knows it before the host has it.
type NextMessage struct {
	ID          string
	Content     string
	CreatedAt   time.Time
	Provisional bool
	// ResponseMode is the message's ("spoken" for a call turn, "" typed).
	ResponseMode string
}

// ErrUnknownHead is a previous Run's head NextRunHead can't carry over: not
// a person's plain message with its run context.
var ErrUnknownHead = errors.New("the previous run's head is not a person's message with its run context")

// NextRunHead is the head a Run answering next starts with, the entries the
// host writes at its start (its run context and the message's entry),
// carried over from prev, the head of the chat's previous Run in session,
// as the host wrote it: the same person and chat, the next message. The
// message entry and the respond_to section are rebuilt with the builders
// the host uses; the run context's other sections are kept as they were,
// as a windowed Run sends them every time (ContextInput.Whole). What the
// host adds for a particular message (a quote, a command, files, a reply
// parent) is not predicted: the host's head then differs from this one.
func NextRunHead(prev []*models.SessionEntry, session *models.AgentSession, runID string, step int64, next NextMessage) ([]*models.SessionEntry, error) {
	if session == nil || runID == "" || next.ID == "" {
		return nil, errors.New("a run's head needs its session, run and message")
	}
	var message *models.ChannelMessage
	for _, entry := range prev {
		if entry != nil && entry.Type == models.SessionEntryUser && entry.User != nil && entry.User.Origin == models.UserEntryChannelMessage && entry.User.Author.Type == "user" {
			message = &models.ChannelMessage{
				ID: next.ID, Scope: session.Scope, Sender: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: entry.User.Author.ID},
				SenderDisplayName: entry.User.Author.DisplayName, Content: next.Content, CreatedAt: next.CreatedAt.UTC(),
				Provisional: next.Provisional, ResponseMode: next.ResponseMode,
			}
		}
	}
	if message == nil {
		return nil, ErrUnknownHead
	}
	head := make([]*models.SessionEntry, 0, len(prev))
	for _, entry := range prev {
		switch {
		case entry == nil:
		case entry.Type == models.SessionEntryUser && entry.User != nil && entry.User.Origin == models.UserEntryChannelMessage:
			head = append(head, conversationMessageEntry(session.ID, runID, message, conversationMessageAttribution(message, session, false), conversationMessageAttachments{}, nil))
		case entry.Type == models.SessionEntryNote && entry.Note != nil && entry.Note.Kind == models.NoteRunContext:
			note, err := nextRunContextNote(entry.Note.Text, session, runID, step, message)
			if err != nil {
				return nil, err
			}
			head = append(head, note)
		default:
			return nil, ErrUnknownHead
		}
	}
	return head, nil
}

// nextRunContextNote is prev's run context with its first section, the
// respond_to section every chat Run's note starts with, rebuilt for
// message.
func nextRunContextNote(prev string, session *models.AgentSession, runID string, step int64, message *models.ChannelMessage) (*models.SessionEntry, error) {
	body, ok := strings.CutPrefix(prev, runContextOpen)
	if ok {
		body, ok = strings.CutSuffix(body, runContextClose)
	}
	if !ok || !strings.HasPrefix(body, "Reply to message ") {
		return nil, ErrUnknownHead
	}
	sections := strings.Split(body, "\n\n")
	sections[0] = RunContextRespondTo(ContextInput{
		Run: &models.AgentRun{ID: runID, Source: models.RunSourceChat}, Session: session,
		Conversation: &models.Conversation{Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent}}, Trigger: message,
	})
	key := models.RunContextSourceKey(runID)
	entry := &models.SessionEntry{
		ID: models.SessionEntryID(session.ID, key), Scope: session.Scope, SessionID: session.ID, RunID: runID, Step: step,
		Type: models.SessionEntryNote, SourceKey: key,
		Note: &models.NoteEntry{Kind: models.NoteRunContext, Text: runContextOpen + strings.Join(sections, "\n\n") + runContextClose},
	}
	entry.Tokens = modelstep.EstimateEntryTokens(entry)
	return entry, nil
}
