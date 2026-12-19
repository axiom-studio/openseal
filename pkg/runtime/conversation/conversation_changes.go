package conversation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

const (
	conversationChangeCursorVersion  = 1
	conversationRunProjectionLimit   = 100
	conversationActivityRunBatchSize = 200
)

type ChangeRequest struct {
	Scope          models.Scope
	ConversationID string
	Cursor         string
	Limit          int
	ActiveAt       time.Time
	Viewer         *models.ConversationViewer
}

// ChangeSet is a portable, transport-neutral projection for
// reconnect-safe channel observation. Messages and rounds are durable deltas;
// Runs, summary-first Activity projections, leased presence, action approvals
// and Skill setup requests are authoritative current projections when their
// digest changes. Consumers
// merge by stable identity and revision. Raw Activity payloads never travel on
// the reconnecting channel stream (except the {from, to} of an approval mode
// change); detail remains available from the bounded canonical Activity feed.
type ChangeSet struct {
	Conversation *models.Conversation               `json:"conversation"`
	Messages     []*models.ChannelMessage           `json:"messages"`
	Rounds       []*models.ParticipationRoundResult `json:"rounds"`
	Runs         []*models.AgentRun                 `json:"runs"`
	Activity     []models.ActivityProjection        `json:"activity"`
	Presence     []*models.ConversationPresence     `json:"presence"`
	// Approvals are every pending approval for this conversation's Runs plus
	// the most recently decided ones, each with a resolved ConversationContext.
	Approvals []*models.ApprovalCheckpoint `json:"approvals"`
	// SkillSetupRequests are every pending setup request for this
	// conversation plus the most recently resolved or dismissed ones.
	SkillSetupRequests []*SkillSetupRequest `json:"skillSetupRequests"`
	// Runbooks are the live state of the routines shown by routine visuals
	// in this conversation and of the scheduled tasks created from it.
	Runbooks []*Runbook `json:"runbooks"`
	// Calls are the conversation's call sessions and their open or
	// withdrawn turns, sent whole when they change (CallsChanged).
	Calls CallProjection `json:"calls"`
	// ReactionEvents are durable deltas like Messages: conversation.reaction
	// added/removed events stored after the cursor, in Sequence order, on
	// messages the viewer can see. Each carries its message's current
	// reactions. Messages themselves carry reactions as of when they are read.
	ReactionEvents []*models.ConversationReactionEvent `json:"reactionEvents"`
	// SurfaceInteractions are durable deltas like Messages: interactions
	// stored after the cursor, in Sequence order. SurfaceInteractionsChanged
	// is set when the page carries any, and on the initial page.
	SurfaceInteractions        []*models.SurfaceInteraction `json:"surfaceInteractions"`
	RunsChanged                bool                         `json:"runsChanged"`
	ActivityChanged            bool                         `json:"activityChanged"`
	PresenceChanged            bool                         `json:"presenceChanged"`
	ApprovalsChanged           bool                         `json:"approvalsChanged"`
	SkillSetupRequestsChanged  bool                         `json:"skillSetupRequestsChanged"`
	RunbooksChanged            bool                         `json:"runbooksChanged"`
	SurfaceInteractionsChanged bool                         `json:"surfaceInteractionsChanged"`
	CallsChanged               bool                         `json:"callsChanged"`
	Cursor                     string                       `json:"cursor"`
	HasChanges                 bool                         `json:"hasChanges"`
	HasMore                    bool                         `json:"hasMore"`
}

type conversationChangeCursor struct {
	Version              int    `json:"version"`
	ConversationID       string `json:"conversationId"`
	ConversationRevision int64  `json:"conversationRevision"`
	MessageSequence      int64  `json:"messageSequence"`
	RoundRevision        int64  `json:"roundRevision"`
	InteractionSequence  int64  `json:"interactionSequence,omitempty"`
	ReactionSequence     int64  `json:"reactionSequence,omitempty"`
	RunDigest            string `json:"runDigest,omitempty"`
	ActivityDigest       string `json:"activityDigest,omitempty"`
	PresenceDigest       string `json:"presenceDigest,omitempty"`
	ApprovalDigest       string `json:"approvalDigest,omitempty"`
	SkillSetupDigest     string `json:"skillSetupDigest,omitempty"`
	RunbookDigest        string `json:"runbookDigest,omitempty"`
	CallDigest           string `json:"callDigest,omitempty"`
}

type ChangeService struct {
	conversations *Service
	portfolio     models.PortfolioStore
	activity      models.RunActivityStore
	approvals     conversationApprovalStore
	skillSetups   SkillSetupRequestReader
	runbooks      models.RunbookActivationStore
	now           func() time.Time
}

func NewChangeService(conversationStore models.ConversationStore, portfolio models.PortfolioStore, opts ...models.ServiceOption) (*ChangeService, error) {
	if conversationStore == nil || portfolio == nil {
		return nil, errors.New("conversation and portfolio stores are required")
	}
	service := &ChangeService{conversations: NewService(conversationStore, opts...), portfolio: portfolio, now: models.ClockFrom(opts)}
	service.activity, _ = portfolio.(models.RunActivityStore)
	service.approvals, _ = portfolio.(conversationApprovalStore)
	if store, ok := portfolio.(models.SkillSetupRequestStore); ok {
		service.skillSetups = store.ListSkillSetupRequests
	}
	service.runbooks, _ = portfolio.(models.RunbookActivationStore)
	return service, nil
}

func (s *ChangeService) ListChanges(ctx context.Context, req ChangeRequest) (*ChangeSet, error) {
	if s == nil || s.conversations == nil || s.portfolio == nil {
		return nil, errors.New("conversation change service is not configured")
	}
	if err := req.Scope.Validate(); err != nil {
		return nil, err
	}
	conversationID := strings.TrimSpace(req.ConversationID)
	if !models.IsValidOpaqueIdentifier(conversationID, 128) {
		return nil, fmt.Errorf("%w: conversation id is required", models.ErrInvalidConversation)
	}
	limit := req.Limit
	if limit == 0 {
		limit = models.DefaultConversationChangeLimit
	}
	if limit < 1 || limit > models.MaximumConversationChangeLimit {
		return nil, fmt.Errorf("%w: conversation change limit must be between 1 and %d", models.ErrInvalidConversation, models.MaximumConversationChangeLimit)
	}
	cursor, initial, err := decodeConversationChangeCursor(req.Cursor, conversationID)
	if err != nil {
		return nil, err
	}
	conversation, err := s.conversations.GetConversation(ctx, req.Scope, conversationID)
	if err != nil {
		return nil, err
	}

	rawMessages, err := s.conversations.store.ListChannelMessages(ctx, models.ChannelMessageFilter{
		Scope: req.Scope, ConversationID: conversationID, AfterSequence: cursor.MessageSequence, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	revised, revisedThrough, revisedHasMore, err := s.listRevisedMessages(ctx, conversation, cursor, initial, limit)
	if err != nil {
		return nil, err
	}
	// Revised messages were delivered before; they come first, in sequence
	// order with the new ones.
	messages := append(revised, rawMessages...)
	if req.Viewer != nil {
		messages, err = s.conversations.filterVisibleChannelMessages(ctx, req.Scope, conversationID, rawMessages, *req.Viewer)
		if err != nil {
			return nil, err
		}
	}
	nextMessageSequence := cursor.MessageSequence
	if len(rawMessages) > 0 {
		nextMessageSequence = rawMessages[len(rawMessages)-1].Sequence
	}
	messageHasMore := len(rawMessages) == limit && nextMessageSequence < conversation.LastSequence

	// Read one past the page to learn whether more interactions remain. Like
	// messages, the cursor advances over hidden interactions too.
	rawInteractions, err := s.conversations.store.ListSurfaceInteractions(ctx, models.SurfaceInteractionFilter{
		Scope: req.Scope, ConversationID: conversationID, AfterSequence: cursor.InteractionSequence, Limit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	interactionHasMore := len(rawInteractions) > limit
	if interactionHasMore {
		rawInteractions = rawInteractions[:limit]
	}
	nextInteractionSequence := cursor.InteractionSequence
	if len(rawInteractions) > 0 {
		nextInteractionSequence = rawInteractions[len(rawInteractions)-1].Sequence
	}
	interactions := rawInteractions
	if req.Viewer != nil {
		interactions, err = s.conversations.filterVisibleSurfaceInteractions(ctx, req.Scope, conversationID, rawInteractions, *req.Viewer)
		if err != nil {
			return nil, err
		}
		interactions = withoutOthersOutcomes(interactions, req.Viewer.Participant)
	}
	interactionsChanged := initial || len(interactions) > 0

	// Like interactions, read one past the page; the cursor advances over
	// events on hidden messages too.
	rawReactionEvents, err := s.conversations.store.ListConversationReactionEvents(ctx, req.Scope, conversationID, cursor.ReactionSequence, limit+1)
	if err != nil {
		return nil, err
	}
	reactionHasMore := len(rawReactionEvents) > limit
	if reactionHasMore {
		rawReactionEvents = rawReactionEvents[:limit]
	}
	nextReactionSequence := cursor.ReactionSequence
	if len(rawReactionEvents) > 0 {
		nextReactionSequence = rawReactionEvents[len(rawReactionEvents)-1].Sequence
	}
	reactionEvents, err := s.conversations.visibleReactionEvents(ctx, req.Scope, conversationID, rawReactionEvents, req.Viewer)
	if err != nil {
		return nil, err
	}
	messages, err = withMessageReactions(ctx, s.conversations.store, messages)
	if err != nil {
		return nil, err
	}

	rounds, roundHasMore, nextRoundRevision, err := s.listRoundsAfter(ctx, req.Scope, conversationID, cursor.RoundRevision, limit)
	if err != nil {
		return nil, err
	}
	if req.Viewer != nil {
		rounds, err = s.filterVisibleRounds(ctx, req.Scope, conversationID, rounds, *req.Viewer)
		if err != nil {
			return nil, err
		}
	}

	runs, err := s.listConversationRuns(ctx, conversation, req.Viewer)
	if err != nil {
		return nil, err
	}
	runDigest, err := conversationRunProjectionDigest(runs)
	if err != nil {
		return nil, err
	}
	runsChanged := initial || runDigest != cursor.RunDigest
	projectedRuns := runs
	if !runsChanged {
		projectedRuns = []*models.AgentRun{}
	}
	activity, err := s.listConversationActivity(ctx, conversation, runs)
	if err != nil {
		return nil, err
	}
	activityDigest, err := conversationActivityProjectionDigest(activity)
	if err != nil {
		return nil, err
	}
	activityChanged := initial || activityDigest != cursor.ActivityDigest
	projectedActivity := activity
	if !activityChanged {
		projectedActivity = []models.ActivityProjection{}
	}

	approvals, err := s.listConversationApprovals(ctx, conversation, runs)
	if err != nil {
		return nil, err
	}
	approvalDigest, err := conversationApprovalProjectionDigest(approvals)
	if err != nil {
		return nil, err
	}
	approvalsChanged := initial || approvalDigest != cursor.ApprovalDigest
	if !approvalsChanged {
		approvals = []*models.ApprovalCheckpoint{}
	}
	skillSetups, err := s.listConversationSkillSetupRequests(ctx, conversation, runs, req.Viewer)
	if err != nil {
		return nil, err
	}
	skillSetupDigest, err := conversationSkillSetupProjectionDigest(skillSetups)
	if err != nil {
		return nil, err
	}
	skillSetupsChanged := initial || skillSetupDigest != cursor.SkillSetupDigest
	if !skillSetupsChanged {
		skillSetups = []*SkillSetupRequest{}
	}

	runbooks, err := s.listConversationRunbooks(ctx, conversation)
	if err != nil {
		return nil, err
	}
	runbookDigest, err := conversationRunbookProjectionDigest(runbooks)
	if err != nil {
		return nil, err
	}
	runbooksChanged := initial || runbookDigest != cursor.RunbookDigest
	if !runbooksChanged {
		runbooks = []*Runbook{}
	}

	calls, err := s.listConversationCalls(ctx, req.Scope, conversationID)
	if err != nil {
		return nil, err
	}
	callDigest, err := conversationCallProjectionDigest(calls)
	if err != nil {
		return nil, err
	}
	callsChanged := initial || callDigest != cursor.CallDigest
	if !callsChanged {
		calls = CallProjection{Sessions: []*models.CallSession{}, Turns: []*models.CallTurn{}}
	}

	activeAt := req.ActiveAt
	if activeAt.IsZero() {
		activeAt = s.now().UTC()
	}
	presence, err := s.conversations.store.ListConversationPresence(ctx, req.Scope, conversationID, activeAt)
	if err != nil {
		return nil, err
	}
	presenceDigest, err := conversationPresenceProjectionDigest(presence)
	if err != nil {
		return nil, err
	}
	presenceChanged := initial || presenceDigest != cursor.PresenceDigest
	projectedPresence := presence
	if !presenceChanged {
		projectedPresence = []*models.ConversationPresence{}
	}

	next := conversationChangeCursor{
		Version: conversationChangeCursorVersion, ConversationID: conversationID,
		ConversationRevision: revisedThrough, MessageSequence: nextMessageSequence,
		RoundRevision: nextRoundRevision, InteractionSequence: nextInteractionSequence, ReactionSequence: nextReactionSequence, RunDigest: runDigest, ActivityDigest: activityDigest, PresenceDigest: presenceDigest,
		ApprovalDigest: approvalDigest, SkillSetupDigest: skillSetupDigest, RunbookDigest: runbookDigest, CallDigest: callDigest,
	}
	encodedCursor, err := encodeConversationChangeCursor(next)
	if err != nil {
		return nil, err
	}
	hasChanges := initial || conversation.Revision != cursor.ConversationRevision || len(messages) > 0 || len(rounds) > 0 || len(interactions) > 0 || len(reactionEvents) > 0 ||
		runsChanged || activityChanged || presenceChanged || approvalsChanged || skillSetupsChanged || runbooksChanged || callsChanged
	return &ChangeSet{
		Conversation: models.CloneConversation(conversation), Messages: models.CloneChannelMessages(messages), Rounds: cloneParticipationRoundResults(rounds),
		Runs: cloneAgentRuns(projectedRuns), Activity: cloneConversationActivity(projectedActivity), Presence: cloneConversationPresences(projectedPresence),
		Approvals: approvals, SkillSetupRequests: skillSetups, Runbooks: runbooks, Calls: calls, CallsChanged: callsChanged,
		SurfaceInteractions: interactions, SurfaceInteractionsChanged: interactionsChanged, ReactionEvents: reactionEvents,
		RunsChanged: runsChanged, ActivityChanged: activityChanged, PresenceChanged: presenceChanged,
		ApprovalsChanged: approvalsChanged, SkillSetupRequestsChanged: skillSetupsChanged, RunbooksChanged: runbooksChanged,
		Cursor: encodedCursor, HasChanges: hasChanges, HasMore: messageHasMore || roundHasMore || interactionHasMore || reactionHasMore || revisedHasMore,
	}, nil
}

// listRevisedMessages lists the messages the reader already received that
// changed in place since its cursor's conversation revision (a live turn's
// words), oldest change first. through is the conversation revision the
// next cursor records: the conversation's own, or the last listed change
// when a full page leaves more.
func (s *ChangeService) listRevisedMessages(ctx context.Context, conversation *models.Conversation, cursor conversationChangeCursor, initial bool, limit int) (revised []*models.ChannelMessage, through int64, hasMore bool, err error) {
	// A first page reads every message as it is now; a reader that has
	// received none has nothing to revise.
	if initial || cursor.MessageSequence == 0 || cursor.ConversationRevision == 0 {
		return nil, conversation.Revision, false, nil
	}
	// The conversation was read before this listing, so a change committed
	// after it is past the next cursor and listed again next time.
	revised, err = s.conversations.store.ListChannelMessages(ctx, models.ChannelMessageFilter{
		Scope: conversation.Scope, ConversationID: conversation.ID, RevisedAfter: cursor.ConversationRevision,
		BeforeSequence: cursor.MessageSequence + 1, Limit: limit,
	})
	if err != nil {
		return nil, 0, false, err
	}
	through = conversation.Revision
	if len(revised) == limit {
		through, hasMore = revised[len(revised)-1].Revision, true
	}
	sort.SliceStable(revised, func(i, j int) bool { return revised[i].Sequence < revised[j].Sequence })
	return revised, through, hasMore, nil
}

// withoutOthersOutcomes drops the server outcome (a quiz grade with its
// correct options and explanation) from interactions another participant
// made, so a viewer cannot learn a quiz's answer before answering it. The
// viewer's own outcomes stay.
func withoutOthersOutcomes(interactions []*models.SurfaceInteraction, viewer models.ConversationParticipant) []*models.SurfaceInteraction {
	out := make([]*models.SurfaceInteraction, len(interactions))
	for index, interaction := range interactions {
		out[index] = interaction
		if interaction == nil || len(interaction.Outcome) == 0 || (interaction.ActorType == viewer.Type && interaction.ActorID == viewer.ID) {
			continue
		}
		redacted := *interaction
		redacted.Outcome = nil
		out[index] = &redacted
	}
	return out
}

// A child inherits its originating message's visibility, not its assigned
// agent's identity. Filter before computing digests or projecting activity so
// hidden work cannot leak through either payloads or change notifications.
func (s *ChangeService) filterVisibleRuns(ctx context.Context, scope models.Scope, conversationID string, runs []*models.AgentRun, viewer models.ConversationViewer) ([]*models.AgentRun, error) {
	visibleRoots := make(map[string]bool)
	var batchedMessages map[string]bool
	if batch, ok := s.conversations.store.(models.ChannelMessageBatchStore); ok {
		ids := make([]string, 0, len(runs))
		for _, run := range runs {
			if run.Kind == models.RunKindConversation {
				if triggerID, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string); strings.TrimSpace(triggerID) != "" {
					ids = append(ids, triggerID)
				}
			}
		}
		messages, err := loadChannelMessageBatches(ctx, batch, scope, conversationID, ids)
		if err != nil {
			return nil, err
		}
		// Missing provenance still excludes a Run. Preserve the point-read
		// path's viewer validation only when a trigger message exists.
		batchedMessages = make(map[string]bool, len(messages))
		if len(messages) > 0 {
			selected := make([]*models.ChannelMessage, 0, len(messages))
			for _, id := range ids {
				if message := messages[id]; message != nil {
					selected = append(selected, message)
					delete(messages, id)
				}
			}
			visible, err := s.conversations.filterVisibleChannelMessages(ctx, scope, conversationID, selected, viewer)
			if err != nil {
				return nil, err
			}
			for _, message := range visible {
				batchedMessages[message.ID] = true
			}
		}
	}
	for _, run := range runs {
		if run.Kind != models.RunKindConversation {
			continue
		}
		triggerID, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string)
		if strings.TrimSpace(triggerID) == "" {
			continue // Unknown provenance is not evidence of viewer access.
		}
		if batchedMessages != nil {
			if batchedMessages[triggerID] {
				visibleRoots[run.ID] = true
			}
			continue
		}
		if _, err := s.conversations.GetVisibleChannelMessage(ctx, scope, conversationID, triggerID, viewer); err != nil {
			if errors.Is(err, models.ErrChannelMessageNotFound) {
				continue
			}
			return nil, err
		}
		visibleRoots[run.ID] = true
	}
	if tasks, ok := s.portfolio.(models.ConversationTaskStore); ok {
		for _, run := range runs {
			if run.Kind != models.RunKindAgentWork && run.Kind != models.RunKindConversation || run.ParentRunID != "" || run.RootRunID != run.ID {
				continue
			}
			task, err := tasks.FindConversationTaskByWorkRunID(ctx, scope, run.ID)
			if errors.Is(err, agentrun.ErrConversationTaskNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if task == nil {
				continue
			}
			conversation, err := s.conversations.GetConversation(ctx, scope, conversationID)
			if err != nil {
				return nil, err
			}
			if source, err := s.ProveConversationTaskRun(ctx, conversation, task, run, &viewer); err != nil {
				return nil, err
			} else if source != nil {
				visibleRoots[run.ID] = true
			}
		}
	}
	visible := make([]*models.AgentRun, 0, len(runs))
	for _, run := range runs {
		if visibleRoots[run.ID] || visibleRoots[run.RootRunID] {
			visible = append(visible, run)
		}
	}
	return visible, nil
}

func (s *ChangeService) filterVisibleRounds(ctx context.Context, scope models.Scope, conversationID string, rounds []*models.ParticipationRoundResult, viewer models.ConversationViewer) ([]*models.ParticipationRoundResult, error) {
	visible := make([]*models.ParticipationRoundResult, 0, len(rounds))
	for _, result := range rounds {
		if result == nil || result.Round == nil {
			continue
		}
		if triggerID := strings.TrimSpace(result.Round.TriggerMessageID); triggerID != "" {
			if _, err := s.conversations.GetVisibleChannelMessage(ctx, scope, conversationID, triggerID, viewer); err != nil {
				if errors.Is(err, models.ErrChannelMessageNotFound) {
					continue
				}
				return nil, err
			}
		}
		messages, err := s.conversations.filterVisibleChannelMessages(ctx, scope, conversationID, result.Messages, viewer)
		if err != nil {
			return nil, err
		}
		projected := models.CloneParticipationRoundResult(result, result.Replayed)
		projected.Messages = messages
		visible = append(visible, projected)
	}
	return visible, nil
}

func (s *ChangeService) listRoundsAfter(
	ctx context.Context,
	scope models.Scope,
	conversationID string,
	afterRevision int64,
	limit int,
) ([]*models.ParticipationRoundResult, bool, int64, error) {
	const pageSize = 500
	all := make([]*models.ParticipationRoundResult, 0)
	for offset := 0; ; offset += pageSize {
		page, err := s.conversations.ListParticipationRounds(ctx, models.ParticipationRoundFilter{
			Scope: scope, ConversationID: conversationID, Limit: pageSize, Offset: offset,
		})
		if err != nil {
			return nil, false, afterRevision, err
		}
		for _, result := range page {
			if result != nil && result.Round != nil && result.Round.ConversationRevision > afterRevision {
				all = append(all, result)
			}
		}
		if len(page) < pageSize {
			break
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Round.ConversationRevision != all[j].Round.ConversationRevision {
			return all[i].Round.ConversationRevision < all[j].Round.ConversationRevision
		}
		return all[i].Round.ID < all[j].Round.ID
	})
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	nextRevision := afterRevision
	if len(all) > 0 {
		nextRevision = all[len(all)-1].Round.ConversationRevision
	}
	return all, hasMore, nextRevision, nil
}

func (s *ChangeService) listConversationRuns(ctx context.Context, conversation *models.Conversation, viewers ...*models.ConversationViewer) ([]*models.AgentRun, error) {
	const pageSize = 500
	all := make([]*models.AgentRun, 0)
	for offset := 0; ; offset += pageSize {
		var page []*models.AgentRun
		var err error
		if indexed, ok := s.portfolio.(models.ConversationForegroundRunsReadStore); ok {
			page, err = indexed.ListConversationForegroundRuns(ctx, conversation.Scope, conversation.Owner, conversation.ID, pageSize, offset)
		} else {
			page, err = s.portfolio.ListAgentRuns(ctx, models.AgentRunFilter{
				Scope: conversation.Scope, Kind: models.RunKindConversation, Owner: &conversation.Owner, Limit: pageSize, Offset: offset,
				ConversationID: conversation.ID,
			})
		}
		if err != nil {
			return nil, err
		}
		for _, run := range page {
			if run == nil {
				continue
			}
			if run.ConcurrencyKey == conversation.ID {
				all = append(all, run)
				continue
			}
			if run.Scope != conversation.Scope || run.Owner != conversation.Owner || run.Kind != models.RunKindConversation ||
				run.Context[models.ConversationRunConversationIDContextKey] != conversation.ID {
				continue
			}
			// An Agent's lane of this conversation, or of one of its threads.
			thread, _ := run.Context["threadRootMessageId"].(string)
			if run.ConcurrencyKey != models.ConversationRunLane(conversation.ID, thread, run.AssignedAgentID) {
				continue
			}
			if thread != "" {
				if s.conversations == nil {
					continue
				}
				triggerID, _ := run.Context[models.ConversationRunTriggerIDContextKey].(string)
				trigger, err := s.conversations.GetChannelMessage(ctx, conversation.Scope, conversation.ID, triggerID)
				if err != nil {
					if errors.Is(err, models.ErrChannelMessageNotFound) {
						continue
					}
					return nil, err
				}
				if models.ExternalConversationThreadRoot(conversation, trigger) != thread {
					continue
				}
			}
			all = append(all, run)
		}
		if len(page) < pageSize {
			break
		}
	}
	// Delegated work may outlive the reply that launched it. Batch exact
	// durable root within this scope; do not infer membership from copied goals
	// or require children to share the initiating agent's owner identity.
	roots := append([]*models.AgentRun(nil), all...)
	rootByID := make(map[string]*models.AgentRun, len(roots))
	rootIDs := make([]string, 0, len(roots))
	for _, root := range roots {
		rootByID[root.ID] = root
		rootIDs = append(rootIDs, root.ID)
	}
	for start := 0; start < len(rootIDs); start += pageSize {
		batch := rootIDs[start:min(start+pageSize, len(rootIDs))]
		for offset := 0; ; offset += pageSize {
			page, err := s.portfolio.ListAgentRuns(ctx, models.AgentRunFilter{
				Scope: conversation.Scope, Kind: models.RunKindAgentWork, RootRunIDs: batch, Limit: pageSize, Offset: offset,
			})
			if err != nil {
				return nil, err
			}
			for _, child := range page {
				if rootByID[child.RootRunID] != nil && child.ID != child.RootRunID && child.Scope == conversation.Scope {
					all = append(all, child)
				}
			}
			if len(page) < pageSize {
				break
			}
		}
	}
	var viewer *models.ConversationViewer
	if len(viewers) > 0 {
		viewer = viewers[0]
	}
	taskRuns, taskSources, err := s.listConversationTaskRuns(ctx, conversation, viewer)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*models.AgentRun, len(all)+len(taskRuns))
	for _, run := range all {
		byID[run.ID] = run
	}
	for _, run := range taskRuns {
		byID[run.ID] = run
	}
	// A continued conversation root has moved out of the foreground index.
	// Keep its original children visible through their exact durable root.
	taskRootIDs := make([]string, 0, len(taskRuns))
	for _, run := range taskRuns {
		taskRootIDs = append(taskRootIDs, run.ID)
	}
	for start := 0; start < len(taskRootIDs); start += pageSize {
		batch := taskRootIDs[start:min(start+pageSize, len(taskRootIDs))]
		for offset := 0; ; offset += pageSize {
			page, err := s.portfolio.ListAgentRuns(ctx, models.AgentRunFilter{Scope: conversation.Scope, Kind: models.RunKindAgentWork, RootRunIDs: batch, Limit: pageSize, Offset: offset})
			if err != nil {
				return nil, err
			}
			for _, child := range page {
				if source := taskSources[child.RootRunID]; source != nil && child.ID != child.RootRunID && child.Scope == conversation.Scope {
					byID[child.ID] = child
					taskSources[child.ID] = source
				}
			}
			if len(page) < pageSize {
				break
			}
		}
	}
	all = all[:0]
	for _, run := range byID {
		all = append(all, run)
	}
	if viewer != nil {
		all, err = s.filterVisibleRuns(ctx, conversation.Scope, conversation.ID, all, *viewer)
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
			return all[i].UpdatedAt.After(all[j].UpdatedAt)
		}
		return all[i].ID > all[j].ID
	})
	active := make([]*models.AgentRun, 0, len(all))
	terminal := make([]*models.AgentRun, 0, min(len(all), conversationRunProjectionLimit))
	for _, run := range all {
		if models.IsTerminalAgentRunStatus(run.Status) {
			if len(terminal) < conversationRunProjectionLimit {
				terminal = append(terminal, run)
			}
			continue
		}
		active = append(active, run)
	}
	result := append(active, terminal...)
	// Keep the originating message linkage when a recent/active child survives
	// the terminal-history window but its completed root does not.
	included := make(map[string]bool, len(result))
	for _, run := range result {
		included[run.ID] = true
	}
	for _, run := range append([]*models.AgentRun(nil), result...) {
		root := rootByID[run.RootRunID]
		if source := taskSources[run.ID]; source != nil {
			root = source
		}
		if root != nil && !included[root.ID] {
			result = append(result, root)
			included[root.ID] = true
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (s *ChangeService) listConversationTaskRuns(ctx context.Context, conversation *models.Conversation, viewer *models.ConversationViewer) ([]*models.AgentRun, map[string]*models.AgentRun, error) {
	sources := make(map[string]*models.AgentRun)
	tasks, ok := s.portfolio.(models.ConversationTaskStore)
	if !ok || s.conversations == nil {
		return nil, sources, nil
	}
	filter := models.ConversationTaskFilter{Scope: conversation.Scope, Owner: conversation.Owner, ConversationID: conversation.ID, Limit: conversationRunProjectionLimit}
	if viewer != nil && viewer.Participant.Type == models.ConversationParticipantUser {
		filter.AuthenticatedActor = viewer.Participant
	}
	// A recent terminal window must not displace older active work. Both reads
	// use the exact conversation/actor index, and neither walks task history.
	activeFilter := filter
	activeFilter.ActiveOnly = true
	active, err := tasks.ListConversationTasks(ctx, activeFilter)
	if err != nil {
		return nil, nil, err
	}
	recent, err := tasks.ListConversationTasks(ctx, filter)
	if err != nil {
		return nil, nil, err
	}
	runs := make([]*models.AgentRun, 0, len(active)+len(recent))
	seen := make(map[string]bool, len(active)+len(recent))
	for _, result := range append(active, recent...) {
		if result == nil || result.Task == nil || result.WorkRun == nil || seen[result.WorkRun.ID] {
			continue
		}
		source, err := s.ProveConversationTaskRun(ctx, conversation, result.Task, result.WorkRun, viewer)
		if err != nil {
			return nil, nil, err
		}
		if source == nil {
			continue
		}
		seen[result.WorkRun.ID] = true
		runs = append(runs, result.WorkRun)
		sources[result.WorkRun.ID] = source
	}
	return runs, sources, nil
}

type conversationChangeTaskProofStore struct {
	models.ConversationStore
	models.ConversationTaskStore
	models.PortfolioStore
}

// A task is its own run root. Its source, actor, thread, and message visibility
// must therefore be proven from persisted task identity rather than inferred
// from a copied conversation/task context on arbitrary work.
func (s *ChangeService) ProveConversationTaskRun(ctx context.Context, conversation *models.Conversation, task *models.ConversationTask, work *models.AgentRun, viewer *models.ConversationViewer) (*models.AgentRun, error) {
	if task == nil || work == nil || task.Validate() != nil || task.Scope != conversation.Scope || task.Owner != conversation.Owner ||
		task.ConversationID != conversation.ID || !models.ConversationTaskMatchesWorkRun(task, work) ||
		viewer != nil && viewer.Participant.Type == models.ConversationParticipantUser && viewer.Participant != task.AuthenticatedActor {
		return nil, nil
	}
	tasks, ok := s.portfolio.(models.ConversationTaskStore)
	if !ok {
		return nil, nil
	}
	proofStore := conversationChangeTaskProofStore{ConversationStore: s.conversations.store, ConversationTaskStore: tasks, PortfolioStore: s.portfolio}
	workTask, sourceReport, err := TaskForReport(ctx, proofStore, work)
	if errors.Is(err, models.ErrInvalidConversationTask) || errors.Is(err, agentrun.ErrConversationTaskNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if workTask == nil || sourceReport || !models.SameConversationTask(task, workTask) {
		return nil, nil
	}
	source, err := s.portfolio.GetAgentRun(ctx, task.Scope, task.SourceRunID)
	if errors.Is(err, models.ErrRunNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if source == nil || source.ParentRunID != "" || source.RootRunID != source.ID {
		return nil, nil
	}
	if task.Mode == models.ConversationTaskModeContinuation {
		if !models.ConversationTaskMatchesWorkRun(task, source) {
			return nil, nil
		}
	} else {
		if source.Status != models.AgentRunStatusCompleted || source.LastAppliedTurn != task.SourceTurnNumber || models.ValidateConversationRun(source) != nil {
			return nil, nil
		}
		sourceTask, sourceReport, err := TaskForReport(ctx, proofStore, source)
		if errors.Is(err, models.ErrInvalidConversationTask) || errors.Is(err, agentrun.ErrConversationTaskNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if sourceTask == nil || !sourceReport || !models.SameConversationTask(task, sourceTask) {
			return nil, nil
		}
	}
	var message *models.ChannelMessage
	if viewer != nil {
		message, err = s.conversations.GetVisibleChannelMessage(ctx, task.Scope, task.ConversationID, task.SourceMessageID, *viewer)
	} else {
		message, err = s.conversations.GetChannelMessage(ctx, task.Scope, task.ConversationID, task.SourceMessageID)
	}
	if errors.Is(err, models.ErrChannelMessageNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if message == nil || message.ID != task.SourceMessageID || message.Scope != task.Scope || message.ConversationID != task.ConversationID {
		return nil, nil
	}
	sourceThread, _ := source.Context["threadRootMessageId"].(string)
	if sourceThread != models.ExternalConversationThreadRoot(conversation, message) {
		return nil, nil
	}
	actor := message.Sender
	if actor.Type == models.ConversationParticipantService && message.Initiator != nil {
		actor = *message.Initiator
	}
	thread := message.ThreadRootID
	if thread == "" {
		thread = message.ID
	}
	if actor != task.AuthenticatedActor || thread != task.ThreadRootID {
		return nil, nil
	}
	return source, nil
}

func (s *ChangeService) listConversationActivity(ctx context.Context, conversation *models.Conversation, runs []*models.AgentRun) ([]models.ActivityProjection, error) {
	if s.activity == nil || conversation == nil {
		return []models.ActivityProjection{}, nil
	}
	// The conversation's own activity stream (for example approval mode
	// changes) is listed together with its Runs' activity.
	runIDs := make([]string, 0, len(runs)+1)
	runIDs = append(runIDs, models.ActivityStreamID(&models.ActivityEvent{ConversationRefs: []string{conversation.ID}}))
	for _, run := range runs {
		runIDs = append(runIDs, run.ID)
	}
	byID := make(map[string]*models.ActivityEvent)
	for start := 0; start < len(runIDs); start += conversationActivityRunBatchSize {
		end := min(start+conversationActivityRunBatchSize, len(runIDs))
		events, err := s.activity.ListActivity(ctx, models.ActivityFilter{
			Scope: conversation.Scope, RunIDs: runIDs[start:end], Descending: true, Limit: conversationRunProjectionLimit,
		})
		if err != nil {
			return nil, err
		}
		for _, event := range events {
			byID[event.ID] = event
		}
	}
	result := make([]*models.ActivityEvent, 0, len(byID))
	for _, event := range byID {
		result = append(result, event)
	}
	sort.Slice(result, func(i, j int) bool {
		if !result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].CreatedAt.After(result[j].CreatedAt)
		}
		if result[i].Sequence != result[j].Sequence {
			return result[i].Sequence > result[j].Sequence
		}
		return result[i].ID > result[j].ID
	})
	if len(result) > conversationRunProjectionLimit {
		result = result[:conversationRunProjectionLimit]
	}
	projected := make([]models.ActivityProjection, 0, len(result))
	for _, event := range result {
		projection := models.ProjectActivityEvent(event, false)
		// An approval mode change carries only the two mode names, which the
		// conversation view renders; other payloads stay on the Activity feed.
		if event.EventType == ApprovalModeChangedEvent {
			projection.Payload = map[string]interface{}{"from": event.Payload["from"], "to": event.Payload["to"]}
		}
		projected = append(projected, projection)
	}
	return projected, nil
}

func conversationActivityProjectionDigest(events []models.ActivityProjection) (string, error) {
	values := make([]struct {
		ID       string `json:"id"`
		Sequence int64  `json:"sequence"`
	}, 0, len(events))
	for _, event := range events {
		values = append(values, struct {
			ID       string `json:"id"`
			Sequence int64  `json:"sequence"`
		}{ID: event.ID, Sequence: event.Sequence})
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return models.SHA256Digest(encoded), nil
}

func cloneConversationActivity(events []models.ActivityProjection) []models.ActivityProjection {
	result := make([]models.ActivityProjection, len(events))
	copy(result, events)
	return result
}

func conversationRunProjectionDigest(runs []*models.AgentRun) (string, error) {
	values := make([]struct {
		ID       string                `json:"id"`
		Revision int64                 `json:"revision"`
		Status   models.AgentRunStatus `json:"status"`
	}, 0, len(runs))
	for _, run := range runs {
		values = append(values, struct {
			ID       string                `json:"id"`
			Revision int64                 `json:"revision"`
			Status   models.AgentRunStatus `json:"status"`
		}{ID: run.ID, Revision: run.Revision, Status: run.Status})
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return models.SHA256Digest(encoded), nil
}

func conversationPresenceProjectionDigest(presence []*models.ConversationPresence) (string, error) {
	values := cloneConversationPresences(presence)
	sort.Slice(values, func(i, j int) bool {
		left := string(values[i].Participant.Type) + ":" + values[i].Participant.ID
		right := string(values[j].Participant.Type) + ":" + values[j].Participant.ID
		return left < right
	})
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return models.SHA256Digest(encoded), nil
}

func encodeConversationChangeCursor(cursor conversationChangeCursor) (string, error) {
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeConversationChangeCursor(value, conversationID string) (conversationChangeCursor, bool, error) {
	if strings.TrimSpace(value) == "" {
		return conversationChangeCursor{Version: conversationChangeCursorVersion, ConversationID: conversationID}, true, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return conversationChangeCursor{}, false, fmt.Errorf("%w: invalid conversation change cursor", models.ErrInvalidConversation)
	}
	var cursor conversationChangeCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.Version != conversationChangeCursorVersion ||
		cursor.ConversationID != conversationID || cursor.ConversationRevision < 0 || cursor.MessageSequence < 0 || cursor.RoundRevision < 0 || cursor.InteractionSequence < 0 {
		return conversationChangeCursor{}, false, fmt.Errorf("%w: invalid conversation change cursor", models.ErrInvalidConversation)
	}
	return cursor, false, nil
}

func cloneParticipationRoundResults(in []*models.ParticipationRoundResult) []*models.ParticipationRoundResult {
	out := make([]*models.ParticipationRoundResult, 0, len(in))
	for _, result := range in {
		out = append(out, models.CloneParticipationRoundResult(result, result != nil && result.Replayed))
	}
	return out
}

func cloneAgentRuns(in []*models.AgentRun) []*models.AgentRun {
	out := make([]*models.AgentRun, 0, len(in))
	for _, run := range in {
		out = append(out, models.CloneAgentRun(run))
	}
	return out
}

func cloneConversationPresences(in []*models.ConversationPresence) []*models.ConversationPresence {
	out := make([]*models.ConversationPresence, 0, len(in))
	for _, presence := range in {
		out = append(out, models.CloneConversationPresence(presence))
	}
	return out
}
