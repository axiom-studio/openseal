package conversation

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	kernelagent "github.com/axiom-studio/openseal/pkg/agent"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Channel messages reach a chat session as user entries (run-loop section 05
// §4.4). The entry's first content part is the formatted message: a header
// line with the sender, attribution, message id and time, the quoted message,
// the text and the attached files. Attachment parts follow (§4.6). The
// renderer sends only the content parts; the other UserEntry fields are
// metadata for UIs, tests and dedupe.

const (
	conversationMessageTimeLayout = "2006-01-02 15:04 UTC"
	conversationMessageNoText     = "(no text)"
	// conversationAttachedNameBytes caps one file name on the "Attached:" line.
	conversationAttachedNameBytes = 200
)

// Message attributions, as the header shows them.
const (
	conversationAttributionUser      = "user"
	conversationAttributionAgent     = "agent"
	conversationAttributionTeammate  = "agent, teammate"
	conversationAttributionElsewhere = "you, elsewhere"
	conversationAttributionService   = "service"
)

// conversationMessageAttribution says who a message is from, seen by the
// session's Agent. A message of the session's own Agent reaches the session
// only when it was produced by another session (catch-up skips its own), so it
// is "you, elsewhere".
func conversationMessageAttribution(message *models.ChannelMessage, session *models.AgentSession, teamOwned bool) string {
	if message == nil {
		return conversationAttributionService
	}
	switch message.Sender.Type {
	case models.ConversationParticipantUser:
		return conversationAttributionUser
	case models.ConversationParticipantAgent:
		if session != nil && session.AgentID != "" && message.Sender.ID == session.AgentID {
			return conversationAttributionElsewhere
		}
		if teamOwned {
			return conversationAttributionTeammate
		}
		return conversationAttributionAgent
	case models.ConversationParticipantTeam:
		return conversationAttributionAgent
	default:
		return conversationAttributionService
	}
}

// conversationMessageAuthor is the entry author for a sender. Team senders
// speak as agents; anything that is not a person or an agent is the service.
func conversationMessageAuthor(message *models.ChannelMessage) models.SessionAuthor {
	author := models.SessionAuthor{ID: message.Sender.ID, DisplayName: message.SenderDisplayName}
	switch message.Sender.Type {
	case models.ConversationParticipantUser:
		author.Type = "user"
	case models.ConversationParticipantAgent, models.ConversationParticipantTeam:
		author.Type = "agent"
	default:
		author.Type = "service"
	}
	return author
}

// renderConversationMessageHeader is the bracketed first line of a message,
// with each optional piece only when its field is set:
//
//	[<name> (<attribution> <senderId>) · <messageId> · <createdAt>
//	 · replying to <id> · edits <id> · historical, occurred <time>
//	 · via <provider> <channelName|channelId> <participantId>
//	 · still talking, may be incomplete]
func renderConversationMessageHeader(message *models.ChannelMessage, attribution string) string {
	name := message.SenderDisplayName
	if strings.TrimSpace(name) == "" {
		name = message.Sender.ID
	}
	sender := attribution
	if message.Sender.ID != "" {
		sender += " " + message.Sender.ID
	}
	pieces := []string{fmt.Sprintf("%s (%s)", name, sender), message.ID}
	if !message.CreatedAt.IsZero() {
		pieces = append(pieces, MessageTime(message.CreatedAt))
	}
	if message.ReplyToMessageID != "" {
		pieces = append(pieces, "replying to "+message.ReplyToMessageID)
	}
	if message.SupersedesMessageID != "" {
		pieces = append(pieces, "edits "+message.SupersedesMessageID)
	}
	if message.Historical {
		historical := "historical"
		if source := message.ExternalSource; source != nil && !source.OccurredAt.IsZero() {
			historical += ", occurred " + MessageTime(source.OccurredAt)
		}
		pieces = append(pieces, historical)
	}
	if source := message.ExternalSource; source != nil {
		via := []string{"via", source.Provider}
		if source.ChannelName != "" {
			via = append(via, source.ChannelName)
		} else if source.ChannelID != "" {
			via = append(via, source.ChannelID)
		}
		if source.ParticipantID != "" {
			via = append(via, source.ParticipantID)
		}
		pieces = append(pieces, strings.Join(nonEmptyStrings(via), " "))
	}
	switch {
	case message.IsLiveTurn():
		pieces = append(pieces, SaidLive)
	case message.Provisional:
		// A call turn posted on a stable partial, before the speaker
		// finished: what follows completes or corrects it.
		pieces = append(pieces, StillTalking)
	}
	return "[" + strings.Join(pieces, " · ") + "]"
}

// StillTalking marks a message posted before its speaker finished.
const StillTalking = "still talking, may be incomplete"

// SaidLive marks a live turn whose words have not arrived: the person is
// speaking to the Run's live session, which hears them itself.
const SaidLive = "spoken live, the words are in the audio"

func MessageTime(at time.Time) string {
	return at.UTC().Format(conversationMessageTimeLayout)
}

// renderConversationMessageBody is the header, the quote line, the content,
// the <command> block when a person runs one of commands, the builder
// parameters lines, the "Attached:" line when files are attached and a
// comment block per anchored reference.
func renderConversationMessageBody(message *models.ChannelMessage, attribution string, attached []conversationAttachedArtifact, commands []kernelagent.Command) string {
	lines := []string{renderConversationMessageHeader(message, attribution)}
	if quote := message.Quote; quote != nil && !quote.Unavailable {
		who := quote.SenderDisplayName
		if strings.TrimSpace(who) == "" {
			who = "someone"
		}
		lines = append(lines, fmt.Sprintf("> Quoting %s: \"%s\"", who, quote.Excerpt))
	}
	content := message.Content
	switch {
	case strings.TrimSpace(content) != "":
		lines = append(lines, content)
	case message.BuilderParameters == nil && !message.IsLiveTurn():
		lines = append(lines, conversationMessageNoText)
	}
	lines = append(lines, renderCommandRun(message, commands)...)
	lines = append(lines, renderAgentBuilderParameters(message.BuilderParameters)...)
	lines = append(lines, renderMessagePress(message.Press)...)
	var names, comments []string
	for _, file := range attached {
		if file.Anchor != nil {
			comments = append(comments, renderCommentAnchor(file))
			continue
		}
		name := models.TruncateUTF8(file.Name, conversationAttachedNameBytes)
		if name == "" {
			name = file.ID
		}
		names = append(names, fmt.Sprintf("%s (artifact %s v%d)", name, file.ID, file.Version))
	}
	if len(names) > 0 {
		lines = append(lines, "Attached: "+strings.Join(names, ", "))
	}
	lines = append(lines, comments...)
	return strings.Join(lines, "\n")
}

// conversationMessageEntry is the user entry of one channel message in a
// session. Its id and source key derive from the message id, so ingesting the
// same message twice into one session is a no-op append.
func conversationMessageEntry(sessionID, runID string, message *models.ChannelMessage, attribution string, attachments conversationMessageAttachments, commands []kernelagent.Command) *models.SessionEntry {
	content := make([]models.ContentPart, 0, 1+len(attachments.Parts))
	content = append(content, models.ContentPart{Type: models.ContentPartText, Text: renderConversationMessageBody(message, attribution, attachments.Attached, commands)})
	content = append(content, attachments.Parts...)
	sourceKey := models.ChannelMessageSourceKey(message.ID)
	entry := &models.SessionEntry{
		ID: models.SessionEntryID(sessionID, sourceKey), Scope: message.Scope, SessionID: sessionID, RunID: runID,
		Type: models.SessionEntryUser, SourceKey: sourceKey,
		User: &models.UserEntry{
			Origin: models.UserEntryChannelMessage, Author: conversationMessageAuthor(message), Content: content,
			MessageID: message.ID, ThreadRootID: message.ThreadRootID, ReplyToMessageID: message.ReplyToMessageID,
			MessageSequence: message.Sequence,
		},
	}
	entry.Tokens = modelstep.EstimateEntryTokens(entry)
	return entry
}

// readConversationMessageEntry reads a message's attachments and builds its
// user entry. The attachments get what is left of MaxUserEntryContentBytes
// after the message text and the largest "Attached:" line its references can
// produce.
func readConversationMessageEntry(ctx context.Context, reader *AttachmentReader, conversation *models.Conversation, session *models.AgentSession, runID string, message *models.ChannelMessage, teamOwned bool, commands []kernelagent.Command) *models.SessionEntry {
	attribution := conversationMessageAttribution(message, session, teamOwned)
	budget := models.MaxUserEntryContentBytes - len(renderConversationMessageBody(message, attribution, nil, commands)) - conversationAttachedLineReserve(message)
	var attachments conversationMessageAttachments
	if reader != nil {
		attachments = reader.parts(ctx, conversation, message, budget)
	}
	return conversationMessageEntry(session.ID, runID, message, attribution, attachments, commands)
}

// leadingMention is a bot mention a channel message may start with: Slack's
// <@U123> or a plain @name.
var leadingMention = regexp.MustCompile(`^(?:<@[^>]*>|@\S+)`)

// invokedCommandName is the name of "/name" when text, after leading
// whitespace and one leading mention, starts with it and "/name" is followed
// by the end or whitespace; "" otherwise.
func invokedCommandName(text string) string {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	text = strings.TrimLeftFunc(leadingMention.ReplaceAllLiteralString(text, ""), unicode.IsSpace)
	rest, ok := strings.CutPrefix(text, "/")
	if !ok {
		return ""
	}
	if end := strings.IndexFunc(rest, unicode.IsSpace); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// renderCommandRun is the <command> block of a person's message that runs
// one of the Agent's saved commands: the model reads the saved prompt and
// fills its blanks from what the person wrote after "/name". Any other
// "/word" is ordinary text. The message itself stays as typed.
func renderCommandRun(message *models.ChannelMessage, commands []kernelagent.Command) []string {
	if message == nil || message.Sender.Type != models.ConversationParticipantUser || len(commands) == 0 {
		return nil
	}
	name := invokedCommandName(message.Content)
	if name == "" {
		return nil
	}
	for _, command := range commands {
		if command.Name != name {
			continue
		}
		instruction := "The person ran the /" + name + " command. Do what its prompt says."
		if len(command.Blanks) > 0 {
			instruction = "The person ran the /" + name + " command. Do what its prompt says, filling each {blank} from what they wrote after the command. Ask only for a blank you cannot fill."
		}
		return []string{`<command name="` + name + `">`, instruction, "Prompt:", command.Prompt, "</command>"}
	}
	return nil
}

// conversationAttachedLineReserve bounds the "Attached:" line and the comment
// blocks the message's artifact references can add.
func conversationAttachedLineReserve(message *models.ChannelMessage) int {
	reserve, count := len("\nAttached: "), 0
	for _, ref := range message.References {
		if ref.Kind != models.ConversationReferenceArtifact || count == conversationAttachmentsPerMessage {
			continue
		}
		count++
		if ref.Anchor != nil {
			reserve += commentAnchorReserve(ref)
			continue
		}
		reserve += 2*len(ref.ID) + conversationAttachedNameBytes + len(" (artifact  v)") + 20 + len(", ")
	}
	return reserve
}

func nonEmptyStrings(values []string) []string {
	out := values[:0:0]
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	return out
}

// renderMessagePress is the model's view of a message sent by pressing
// something in an app or a visual: the values it sent, then where it came
// from and what was pressed, e.g. `Inputs: {"symbol":"TCS"}` and
// `(Sent from the app “NSE Stock Board”: pressed “Rebuild now”.)`.
func renderMessagePress(press *models.MessagePress) []string {
	if press == nil {
		return nil
	}
	var lines []string
	if len(press.Values) > 0 {
		lines = append(lines, "Inputs: "+string(press.Values))
	}
	where := "the " + string(press.Kind)
	if press.SourceTitle != "" {
		where += " \u201c" + press.SourceTitle + "\u201d"
	}
	line := "(Sent from " + where + ": pressed \u201c" + press.Label + "\u201d"
	if press.Result != "" {
		line += ", " + string(press.Result)
	}
	return append(lines, line+".)")
}

// renderAgentBuilderParameters is the model's view of a builder message's form
// fields (D7). The model field is left out: it picks the model the builder
// itself runs on, not the new Agent's: "Builder parameters (set in the form): …" and, for a migrated
// draft, "Started draft: …". People never see these lines.
func renderAgentBuilderParameters(parameters *models.AgentBuilderParameters) []string {
	if parameters == nil {
		return nil
	}
	fields := []string{"kind " + parameters.Kind}
	if parameters.Name != "" {
		fields = append(fields, "name \u201c"+parameters.Name+"\u201d")
	}
	lines := []string{"Builder parameters (set in the form): " + strings.Join(fields, "; ")}
	if draft := parameters.Draft; draft != nil && !draft.IsEmpty() {
		var parts []string
		if draft.Purpose != "" {
			parts = append(parts, "purpose "+draft.Purpose)
		}
		if draft.SystemPrompt != "" {
			parts = append(parts, "behaviour "+draft.SystemPrompt)
		}
		if draft.Personality != "" {
			parts = append(parts, "personality "+draft.Personality)
		}
		if len(draft.OperatingPrinciples) > 0 {
			parts = append(parts, "principles: "+strings.Join(draft.OperatingPrinciples, "; "))
		}
		lines = append(lines, "Started draft: "+strings.Join(parts, "; "))
	}
	return lines
}

// MessageEntrySessions reads and rewrites a message's user entry
// (models.AgentSessionStore).
type MessageEntrySessions interface {
	ListAgentSessionEntries(ctx context.Context, filter models.SessionEntryFilter) ([]*models.SessionEntry, error)
	ReviseUserEntry(ctx context.Context, req models.ReviseUserEntryRequest) (*models.SessionEntry, error)
}

// ReviseMessageEntry rewrites the text of message's user entry in the
// session of run, when the Run has read the message: a live turn's words
// arrive after its Run started, and later Runs read the session. The entry's
// other parts are kept; a live turn carries no files.
func ReviseMessageEntry(ctx context.Context, sessions MessageEntrySessions, run *models.AgentRun, message *models.ChannelMessage, now time.Time) error {
	if run.SessionID == "" {
		return nil
	}
	// The entry's id is the ingesting Run's; its source key is the message's.
	entries, err := sessions.ListAgentSessionEntries(ctx, models.SessionEntryFilter{
		Scope: run.Scope, SessionID: run.SessionID, SourceKey: models.ChannelMessageSourceKey(message.ID),
		Types: []models.SessionEntryType{models.SessionEntryUser}, Limit: 1,
	})
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		// Not read yet: the Run reads the message with its words.
		return nil
	}
	entry := entries[0]
	if entry.User == nil || len(entry.User.Content) == 0 {
		return fmt.Errorf("%w: entry %s is not a message entry", models.ErrInvalidSessionEntry, entry.ID)
	}
	text := renderConversationMessageBody(message, conversationMessageAttribution(message, nil, false), nil, nil)
	if entry.User.Content[0].Text == text {
		return nil
	}
	content := models.CloneContentParts(entry.User.Content)
	content[0].Text = text
	revised := models.CloneSessionEntry(entry)
	revised.User.Content = content
	_, err = sessions.ReviseUserEntry(ctx, models.ReviseUserEntryRequest{
		Scope: run.Scope, EntryID: entry.ID, ExpectedRevision: entry.Revision, Content: content,
		Tokens: modelstep.EstimateEntryTokens(revised), Now: now,
	})
	return err
}
