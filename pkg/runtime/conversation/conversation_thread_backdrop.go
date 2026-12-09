package conversation

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/models"
)

const maximumConversationThreadBackdropMessages = 8
const maximumConversationThreadBackdropContentBytes = 1024

// A thread gets a stable, authorized view of the discussion it continued.
// These excerpts are prompt-only context, not entries in its transcript or
// additional authority for the scoped history tool.
func loadConversationThreadBackdrop(ctx context.Context, service *Service, conversation *models.Conversation, trigger *models.ChannelMessage, viewer models.ConversationViewer) ([]*models.ChannelMessage, error) {
	if service == nil || conversation == nil || trigger == nil || !trigger.StartsThread && trigger.ThreadRootID == "" {
		return nil, nil
	}
	rootID := models.ExternalConversationThreadRoot(conversation, trigger)
	if rootID == "" {
		return nil, nil
	}
	root, err := service.GetVisibleChannelMessage(ctx, conversation.Scope, conversation.ID, rootID, viewer)
	if err != nil {
		return nil, err
	}
	if !root.StartsThread {
		return nil, nil
	}
	// A shared agent can see messages that this caller cannot. Derive the
	// caller only from the canonical root and intersect both viewers; agent
	// access alone must never disclose another person's private discussion.
	actor := root.Sender
	if actor.Type == models.ConversationParticipantService && root.Initiator != nil {
		actor = *root.Initiator
	}
	if actor.Type != models.ConversationParticipantUser || actor.Validate() != nil {
		return nil, nil
	}
	caller := models.ConversationViewer{Participant: actor}
	filter := models.ChannelMessageFilter{
		Scope: conversation.Scope, ConversationID: conversation.ID,
		BeforeSequence: root.Sequence, Descending: true, Limit: maximumConversationThreadBackdropMessages * 2,
	}
	var parent *models.ChannelMessage
	if root.ReplyToMessageID != "" {
		parent, err = service.GetVisibleChannelMessage(ctx, conversation.Scope, conversation.ID, root.ReplyToMessageID, viewer)
		if err != nil {
			return nil, err
		}
		filter.ThreadRootID = parent.ThreadRootID
		if filter.ThreadRootID == "" {
			filter.ThreadRootID = parent.ID
		}
	} else {
		filter.ChannelTimeline = true
	}
	// Read one candidate page rather than filling through hidden history. A
	// call backdrop may contain fewer excerpts; it never scans arbitrary older
	// pages merely to fill its prompt allowance.
	prior, err := service.store.ListChannelMessages(ctx, filter)
	if err != nil {
		return nil, err
	}
	prior, err = service.filterVisibleChannelMessages(ctx, filter.Scope, filter.ConversationID, prior, viewer)
	if err != nil {
		return nil, err
	}
	parentID := ""
	if parent != nil {
		parentID = parent.ID
		prior = append(prior, parent)
	}
	prior, err = service.filterVisibleChannelMessages(ctx, filter.Scope, filter.ConversationID, prior, caller)
	if err != nil {
		return nil, err
	}
	parent = nil
	for _, message := range prior {
		if message.ID == parentID {
			parent = message
			break
		}
	}
	selected := make([]*models.ChannelMessage, 0, maximumConversationThreadBackdropMessages)
	seen := make(map[string]bool)
	add := func(message *models.ChannelMessage, exactParent bool) {
		if message == nil || seen[message.ID] || message.Sequence >= root.Sequence || message.Scope != conversation.Scope || message.ConversationID != conversation.ID || message.StartsThread && !exactParent || len(selected) == maximumConversationThreadBackdropMessages {
			return
		}
		seen[message.ID] = true
		selected = append(selected, backdropExcerpt(message))
	}
	// Always retain the exact selected parent, even when a long parent thread
	// has pushed its root outside the most recent page.
	add(parent, true)
	for _, message := range prior {
		add(message, false)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Sequence < selected[j].Sequence })
	return selected, nil
}

// backdropExcerpt is message as a historical excerpt, its content cut to the
// backdrop's bound on a character boundary.
func backdropExcerpt(message *models.ChannelMessage) *models.ChannelMessage {
	excerpt := models.CloneChannelMessage(message)
	excerpt.Historical = true
	if len(excerpt.Content) > maximumConversationThreadBackdropContentBytes {
		end := maximumConversationThreadBackdropContentBytes
		for end > 0 && !utf8.RuneStart(excerpt.Content[end]) {
			end--
		}
		excerpt.Content = excerpt.Content[:end]
	}
	return excerpt
}

// A call's voice reads only the call (spokenturn), so the greeting gets the
// chat's last messages before the call as excerpts, the way a thread gets
// the discussion it continued: prompt-only context, never requests. Only
// messages both the Agent and the person who called may see are used.
func loadConversationCallBackdrop(ctx context.Context, service *Service, conversation *models.Conversation, start *models.ChannelMessage, viewer models.ConversationViewer) ([]*models.ChannelMessage, error) {
	if service == nil || conversation == nil || !models.VoiceCallStartedMessage(start) || start.Initiator == nil || start.Initiator.Type != models.ConversationParticipantUser {
		return nil, nil
	}
	filter := models.ChannelMessageFilter{
		Scope: conversation.Scope, ConversationID: conversation.ID, ChannelTimeline: true,
		BeforeSequence: start.Sequence, Descending: true, Limit: maximumConversationThreadBackdropMessages * 2,
	}
	prior, err := service.store.ListChannelMessages(ctx, filter)
	if err != nil {
		return nil, err
	}
	if prior, err = service.filterVisibleChannelMessages(ctx, filter.Scope, filter.ConversationID, prior, viewer); err != nil {
		return nil, err
	}
	if prior, err = service.filterVisibleChannelMessages(ctx, filter.Scope, filter.ConversationID, prior, models.ConversationViewer{Participant: *start.Initiator}); err != nil {
		return nil, err
	}
	selected := make([]*models.ChannelMessage, 0, maximumConversationThreadBackdropMessages)
	for _, message := range prior {
		if len(selected) == maximumConversationThreadBackdropMessages {
			break
		}
		// Call start and end notices say nothing about the chat.
		if message.Sequence >= start.Sequence || message.Sender.Type == models.ConversationParticipantService || strings.TrimSpace(message.Content) == "" {
			continue
		}
		selected = append(selected, backdropExcerpt(message))
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Sequence < selected[j].Sequence })
	return selected, nil
}
