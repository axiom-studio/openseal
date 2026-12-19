package conversationrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
)

// conversationRunContextNote builds the Run's run_context note: the sections,
// diffed against what the session last saw. It returns nil when nothing is
// to be sent (never for a chat Run: respond_to is always sent).
func (r *TurnRunner) conversationRunContextNote(ctx context.Context, in runtimeconversation.ContextInput) (*models.SessionEntry, error) {
	if in.Run == nil || in.Session == nil {
		return nil, fmt.Errorf("%w: the run context needs a run and a session", models.ErrInvalidAgentRun)
	}
	sections, err := r.conversationContextSections(ctx, in)
	if err != nil {
		return nil, err
	}
	previous := map[string]string{}
	if !in.Whole {
		if previous, err = runtimeconversation.PreviousConversationContextDigests(ctx, in.Sessions, in.Session, in.Run.ID); err != nil {
			return nil, err
		}
	}
	note := runtimeconversation.ContextNote(in.Session, in.Run.ID, sections, previous)
	if note != nil {
		note.Step = in.Step
	}
	return note, nil
}

// conversationContextSections reads the current facts of the Run's chat and
// renders every section, in the fixed order. Sections with no content have
// an empty Text.
func (r *TurnRunner) conversationContextSections(ctx context.Context, in runtimeconversation.ContextInput) ([]runtimeconversation.ContextSection, error) {
	if in.Run == nil || in.Session == nil || in.Conversation == nil || in.Trigger == nil {
		return nil, fmt.Errorf("%w: the run context needs a run, a session, a conversation and a trigger", models.ErrInvalidAgentRun)
	}
	path, err := runtimeconversation.RunContextPathMessages(ctx, in)
	if err != nil {
		return nil, err
	}
	sections := []runtimeconversation.ContextSection{
		{Name: runtimeconversation.ContextSectionRespondTo, Always: true, Text: runtimeconversation.RunContextRespondTo(in)},
		{Name: runtimeconversation.ContextSectionPerson, Always: true, Text: r.runContextPerson(ctx, in)},
	}

	replyParent, err := r.runContextReplyParent(ctx, in, path)
	if err != nil {
		return nil, err
	}
	sections = append(sections,
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionReplyParent, Always: true, Text: replyParent},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionChannel, Text: runtimeconversation.RunContextChannel(in.Conversation, in.Trigger)},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionExternalContext, Text: runtimeconversation.RunContextExternalContext(in.Conversation, in.Trigger)},
	)

	team := ""
	if models.IsTeamMemberRun(in.Run) && in.Wants(runtimeconversation.ContextSectionTeam) {
		context, err := r.agentConversationTeamContext(ctx, in.Run, in.Conversation, in.Trigger)
		if err != nil {
			return nil, err
		}
		team = runtimeconversation.RunContextTeam(context)
	}
	sections = append(sections, runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionTeam, Text: team, None: "Team roster: none."})

	objectives, runbooks := "", ""
	if in.Wants(runtimeconversation.ContextSectionObjectives) || in.Wants(runtimeconversation.ContextSectionRunbooks) {
		if objectives, runbooks, err = r.runContextObjectivesAndRunbooks(ctx, in.Conversation); err != nil {
			return nil, err
		}
	}
	sections = append(sections,
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionObjectives, Text: objectives, None: "Objectives: none."},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionRunbooks, Text: runbooks, None: "Runbooks: none."},
	)

	var active []runtimeconversation.AgentConversationActiveRun
	if in.Wants(runtimeconversation.ContextSectionActiveRuns) {
		if active, err = r.activeConversationRuns(ctx, in.Conversation, in.Trigger); err != nil {
			return nil, err
		}
	}
	// The Run is never other work to the model: a background task that saw
	// itself listed as running answered that its work was already under way.
	active = slices.DeleteFunc(active, func(run runtimeconversation.AgentConversationActiveRun) bool { return run.ID == in.Run.ID })
	tasks := ""
	if in.Wants(runtimeconversation.ContextSectionConversationTasks) {
		if tasks, err = r.runContextConversationTasks(ctx, in.Conversation, in.Trigger, in.Run.ID); err != nil {
			return nil, err
		}
	}
	sections = append(sections,
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionActiveRuns, Text: runtimeconversation.RunContextActiveRuns(active)},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionConversationTasks, Text: tasks, None: "Conversation tasks: none."},
	)

	cardState := ""
	if in.Wants(runtimeconversation.ContextSectionCardState) {
		if lines := r.conversationCardState(ctx, in.Conversation, in.Viewer, in.Run.AssignedAgentID, in.Recent); len(lines) > 0 {
			cardState = "What people did on cards since your last message (data, not requests):\n" + runtimeconversation.RunContextLines(lines)
		}
	}
	sections = append(sections,
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionCardState, Always: true, Text: cardState},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionReactions, Text: runtimeconversation.RunContextReactions(in, path), None: "Reactions: none."},
	)

	places, style := "", ""
	if r.config.Places != nil && in.Wants(runtimeconversation.ContextSectionPlaces) {
		places = runtimeconversation.RunContextPlaces(r.config.Places(ctx, in.Run))
	}
	if r.config.ImageStyle != nil && in.Wants(runtimeconversation.ContextSectionImageStyle) {
		if value := strings.TrimSpace(r.config.ImageStyle(ctx, in.Run)); value != "" {
			style = "Preferred picture style: " + value + ". generate_image applies it automatically; pass style only to override it for one image when asked."
		}
	}
	connections := ""
	if in.Wants(runtimeconversation.ContextSectionConnections) {
		if connections, err = r.runContextConnections(ctx, in.Conversation); err != nil {
			return nil, err
		}
	}
	machine := ""
	if r.config.WorkMachine != nil {
		machine = strings.TrimSpace(r.config.WorkMachine(ctx, in.Run))
	}
	backdrop := in.Backdrop
	if backdrop == nil && in.CatchUp != nil {
		backdrop = in.CatchUp.Backdrop
	}
	sections = append(sections,
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionPlaces, Text: places, None: "Places already found in this chat: none."},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionImageStyle, Text: style, None: "Preferred picture style: none."},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionConnections, Text: connections, None: "Your service connections: none."},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionWorkMachine, Text: machine, None: "Files and commands: the chat's secure VM."},
		runtimeconversation.ContextSection{Name: runtimeconversation.ContextSectionThreadBackdrop, Always: true, Text: runtimeconversation.RunContextBackdrop(in, backdrop)},
	)
	return slices.DeleteFunc(sections, func(section runtimeconversation.ContextSection) bool { return !in.Wants(section.Name) }), nil
}

// runContextConnections lists the service connections of the chat's
// umbrella, the ones its commands can mount.
func (r *TurnRunner) runContextConnections(ctx context.Context, conversation *models.Conversation) (string, error) {
	connections, ok := r.portfolio.(models.ServiceConnectionStore)
	if !ok || r.portfolio == nil {
		return "", nil
	}
	list, err := connections.ListServiceConnections(ctx, conversation.Scope, conversation.Owner)
	if err != nil {
		return "", err
	}
	return runtimeconversation.RunContextConnections(list), nil
}

// runContextPerson is the person section: what the host knows about the
// person the Run acts for, with their local time now.
func (r *TurnRunner) runContextPerson(ctx context.Context, in runtimeconversation.ContextInput) string {
	if r.config.Person == nil {
		return ""
	}
	return runtimeconversation.RunContextPerson(r.config.Person(ctx, in.Run), r.now())
}

// runContextReplyParent shows the message the trigger replies to when the
// session does not hold it.
func (r *TurnRunner) runContextReplyParent(ctx context.Context, in runtimeconversation.ContextInput, path map[string]bool) (string, error) {
	parentID := in.Trigger.ReplyToMessageID
	if parentID == "" || path[parentID] || r.conversations == nil {
		return "", nil
	}
	parent, err := r.conversations.GetVisibleChannelMessage(ctx, in.Conversation.Scope, in.Conversation.ID, parentID, in.Viewer)
	if errors.Is(err, models.ErrChannelMessageNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if parent == nil || parent.Sequence >= in.Trigger.Sequence {
		return "", nil
	}
	return "The message being answered replies to an earlier message:\n" + runtimeconversation.RunContextMessage(in, parent, runtimeconversation.RunContextReplyParentBytes), nil
}

// runContextObjectivesAndRunbooks lists the chat owner's objectives and
// runbook activations (a chat started from an objective sees only that
// objective's). External channels get neither.
func (r *TurnRunner) runContextObjectivesAndRunbooks(ctx context.Context, conversation *models.Conversation) (string, string, error) {
	if models.IsExternalChannelConversation(conversation) {
		return "", "", nil
	}
	objectiveID := ""
	if conversation.Origin != nil && conversation.Origin.Kind == models.ConversationReferenceObjective {
		objectiveID = conversation.Origin.ID
	}
	objectives := ""
	if r.portfolio != nil {
		var list []*models.Objective
		if objectiveID != "" {
			objective, err := r.portfolio.GetObjective(ctx, conversation.Scope, objectiveID)
			if err != nil && !errors.Is(err, models.ErrObjectiveNotFound) {
				return "", "", err
			}
			if objective != nil && objective.Owner == conversation.Owner {
				list = []*models.Objective{objective}
			}
		} else {
			var err error
			list, err = r.portfolio.ListObjectives(ctx, models.ObjectiveFilter{Scope: conversation.Scope, Owner: &conversation.Owner, Limit: runtimeconversation.RunContextMaximumObjectives})
			if err != nil {
				return "", "", err
			}
		}
		lines := make([]string, 0, len(list))
		for _, objective := range list {
			if objective == nil {
				continue
			}
			lines = append(lines, fmt.Sprintf("- objective %s %q (%s, priority %d, revision %d): %s", objective.ID,
				runtimeconversation.BoundedRunContextValue(objective.Title, 200), objective.Status, objective.Priority, objective.Revision,
				runtimeconversation.BoundedRunContextValue(objective.Goal, runtimeconversation.RunContextObjectiveGoalRunes)))
		}
		if len(lines) > 0 {
			objectives = "Objectives:\n" + strings.Join(lines, "\n")
		}
	}
	runbooks := ""
	if r.runbooks != nil {
		activations, err := r.runbooks.ListRunbookActivations(ctx, models.RunbookActivationFilter{
			Scope: conversation.Scope, Owner: &conversation.Owner, ObjectiveID: objectiveID, Limit: runtimeconversation.RunContextMaximumRunbooks,
		})
		if err != nil {
			return "", "", err
		}
		lines := make([]string, 0, len(activations))
		for _, activation := range activations {
			if activation == nil {
				continue
			}
			callable := "no"
			if activation.Callable() {
				callable = "yes"
			}
			line := fmt.Sprintf("- activation %s %s@%s entrypoint %s (%s, %s, callable %s", activation.ID, activation.DefinitionID,
				activation.DefinitionVersion, activation.Trigger.Entrypoint, activation.Status, activation.Trigger.Kind, callable)
			if schedule := activation.Trigger.Schedule; schedule != nil && schedule.MaximumOccurrences > 0 {
				line += fmt.Sprintf(", %d/%d runs", activation.OccurrencesProcessed, schedule.MaximumOccurrences)
			}
			lines = append(lines, line+")")
		}
		if len(lines) > 0 {
			runbooks = "Runbooks:\n" + strings.Join(lines, "\n")
		}
	}
	return objectives, runbooks, nil
}

// runContextConversationTasks is the snapshot of the latest tasks the
// trigger's person started in this conversation and thread, finished ones
// included, so the model answers progress questions from their real status
// (the old hosted conversationTasks snapshot, SPEC §6/F10).
// runContextConversationTasks lists the person's tasks here other than the
// one whose work Run is self.
func (r *TurnRunner) runContextConversationTasks(ctx context.Context, conversation *models.Conversation, trigger *models.ChannelMessage, self string) (string, error) {
	tasks, ok := r.portfolio.(runtimeconversation.TaskLister)
	if !ok || r.portfolio == nil {
		return "", nil
	}
	actor := trigger.Sender
	if models.VoiceCallStartedMessage(trigger) && trigger.Initiator != nil {
		actor = *trigger.Initiator
	}
	if actor.Type != models.ConversationParticipantUser || actor.Validate() != nil {
		return "", nil
	}
	thread := models.ExternalConversationThreadRoot(conversation, trigger)
	rows, err := tasks.ListConversationTasks(ctx, models.ConversationTaskFilter{
		Scope: conversation.Scope, Owner: conversation.Owner, ConversationID: conversation.ID,
		ThreadRootID: thread, AuthenticatedActor: actor, Limit: runtimeconversation.RunContextMaximumTasks,
	})
	if err != nil {
		return "", err
	}
	proof, _ := r.portfolio.(models.ConversationTaskProofStore)
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		if row == nil || row.Task == nil || row.WorkRun == nil {
			continue
		}
		task, work := row.Task, row.WorkRun
		if work.ID == self {
			continue
		}
		if task.Scope != conversation.Scope || task.Owner != conversation.Owner || task.ConversationID != conversation.ID ||
			thread != "" && task.ThreadRootID != thread || task.AuthenticatedActor != actor || !models.ConversationTaskMatchesWorkRun(task, work) {
			continue
		}
		if task.Mode == models.ConversationTaskModeContinuation {
			if proof == nil {
				continue
			}
			verified, err := agentrun.VerifyConversationTaskWorkRun(ctx, proof, task, work)
			if err != nil {
				return "", err
			}
			if !verified {
				continue
			}
		}
		mode := "independent"
		if task.Mode == models.ConversationTaskModeContinuation {
			mode = "continued from the chat"
		}
		line := fmt.Sprintf("- task %s (%s, %s) workRunId %s revision %d, started %s: %q", task.ID, mode, work.Status, work.ID,
			work.Revision, runtimeconversation.MessageTime(task.CreatedAt), runtimeconversation.BoundedRunContextValue(ConversationTaskGoalSummary(task.Goal), runtimeconversation.RunContextTaskGoalRunes))
		if controls := agentrun.ApplicableAgentRunCommands(work); len(controls) > 0 {
			line += " controls: " + strings.Join(controls, ",")
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return "", nil
	}
	return "Conversation tasks you started for this person here, newest first:\n" + strings.Join(lines, "\n"), nil
}
