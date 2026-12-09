package runtime

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/callsession"
	"github.com/axiom-studio/openseal/pkg/runtime/control"
	runtimeconversation "github.com/axiom-studio/openseal/pkg/runtime/conversation"
	"github.com/axiom-studio/openseal/pkg/runtime/looptest"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/spokenturn"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// spokenTurnStep drives one chat Run whose trigger has responseMode and
// returns its first model step's request.
func spokenTurnStep(t *testing.T, store models.KernelStore, responseMode string) models.ModelStepRequest {
	t.Helper()
	f := looptest.NewFixture(t, store,
		looptest.WithHostTool(workspace.OperationRunCommand, func(context.Context, models.HostToolRequest) (models.HostToolResult, error) {
			return models.HostToolResult{}, nil
		}),
		looptest.WithRules(&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("It is Friday.") }}),
	)
	_, run := f.StartChatIn("What day is it?", responseMode)
	f.MustStatus(f.DriveToRest(run.ID, 3), models.AgentRunStatusCompleted)
	return f.Model.Calls(models.ModelStepPurposeStep)[0]
}

func toolNames(req models.ModelStepRequest) map[string]bool {
	names := map[string]bool{}
	for _, tool := range req.Tools {
		names[tool.Name] = true
	}
	return names
}

// The spoken-turn module attaches to a Run only through its trigger: a
// spoken Run's steps carry the spoken reply rules, ask routing for speed and
// declare control tools only (the voice hands work to subagents); a typed
// chat's steps have none of it. A typed chat keeps the visual format; a
// spoken Run swaps it for the file-link rules, since its full answer is
// markdown and the block catalog is most of the prompt.
func TestSpokenTurnModuleShapesOnlySpokenRuns(t *testing.T) {
	looptest.EachStore(t, "spoken_turn_module", func(t *testing.T, store models.KernelStore) {
		read, write := modelstep.HostToolName(workspace.OperationReadFile), modelstep.HostToolName(workspace.OperationWriteFile)

		typed := spokenTurnStep(t, store, "")
		if hasSection(typed, "spoken_rules") || typed.Routing != nil || !hasSection(typed, modelstep.LoopSectionAnswerFormat) {
			t.Fatalf("typed chat sections %#v, routing %#v", typed.System.Sections, typed.Routing)
		}
		if names := toolNames(typed); !names[read] || !names[write] || !names[modelstep.LoadCapabilitiesTool] {
			t.Fatalf("typed chat tools = %v, want every host tool and capability loading", names)
		}

		spoken := spokenTurnStep(t, store, spokenturn.ResponseMode)
		// The spoken rules own the spoken-update wording: there is no
		// separate section for it in either kind of Run.
		if hasSection(typed, "speak_first") || hasSection(spoken, "speak_first") {
			t.Fatal("a step has a speak_first section")
		}
		if !hasSection(spoken, "spoken_rules") || !hasSection(spoken, "answer_files") || hasSection(spoken, modelstep.LoopSectionAnswerFormat) || hasSection(spoken, "capabilities") {
			t.Fatalf("spoken sections = %#v", spoken.System.Sections)
		}
		if spoken.Routing == nil || spoken.Routing.Priority != "speed" {
			t.Fatalf("spoken routing = %#v, want the speed preset", spoken.Routing)
		}
		names := toolNames(spoken)
		for name := range names {
			if !control.IsControlTool(name) {
				t.Fatalf("spoken tools = %v, want control tools only (%s is not one)", names, name)
			}
		}
		if !names[string(models.ControlToolStartSubagents)] || !names[string(models.ControlToolAskUser)] {
			t.Fatalf("spoken tools = %v, want start_subagents and ask_user", names)
		}
		if len(spoken.System.SkillPrompts) != 0 {
			t.Fatalf("spoken step carries %d Skill prompts", len(spoken.System.SkillPrompts))
		}
	})
}

// A spoken Run can neither call nor load a capability: a governed call or a
// load_capabilities call is refused as not available, and nothing runs.
func TestSpokenRunCannotCallOrLoadCapabilities(t *testing.T) {
	looptest.EachStore(t, "spoken_turn_no_capabilities", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(
			&looptest.ModelRule{Name: "try", Times: 1, Reply: func(v looptest.StepView) models.ModelStepResult {
				return looptest.Act("Let me check.",
					looptest.Call(looptest.GovernedTool(v, "lookup"), map[string]any{"id": "4"}),
					looptest.Call(modelstep.LoadCapabilitiesTool, map[string]any{"ids": []string{"action:lookup"}}))
			}},
			&looptest.ModelRule{Name: "answer", Reply: func(looptest.StepView) models.ModelStepResult { return looptest.Say("I could not check.") }},
		))
		f.Dispatch.On("lookup", func(agentrun.ActionDispatchInput) (map[string]interface{}, error) {
			return map[string]interface{}{"status": "open"}, nil
		})
		_, run := f.StartChatIn("Is issue 4 open?", spokenturn.ResponseMode)
		f.MustStatus(f.DriveToRest(run.ID, 3), models.AgentRunStatusCompleted)
		if n := f.Dispatch.Count("lookup"); n != 0 {
			t.Fatalf("lookup dispatched %d times", n)
		}
		var refused int
		for _, entry := range f.Entries(run.ID) {
			if entry.RunID != run.ID || entry.Type != models.SessionEntryTool {
				continue
			}
			if entry.State != models.ToolEntryError || entry.Tool.Result == nil || !strings.Contains(looptest.PartsText(entry.Tool.Result.Content), "tool_not_available") {
				t.Fatalf("tool %s = %s %v, want refused as not available", entry.Tool.Name, entry.State, entry.Tool.Result)
			}
			refused++
		}
		if refused != 2 {
			t.Fatalf("refused calls = %d, want 2", refused)
		}
	})
}

// A call's voice reads the call, not the chat before it: the typed exchange
// reaches the greeting only as a background excerpt in its run context, and
// the next turn sends the greeting's history unchanged as its prefix.
func TestCallVoiceReadsTheCallNotTheWholeChat(t *testing.T) {
	looptest.EachStore(t, "call_voice_history", func(t *testing.T, store models.KernelStore) {
		f := looptest.NewFixture(t, store, looptest.WithRules(&looptest.ModelRule{Name: "answer", When: stepPurpose, Reply: func(v looptest.StepView) models.ModelStepResult {
			return looptest.Say("Reply to " + v.LastUserText())
		}}))
		calls, err := callsession.New(f.Chats, callFixtureConversations{f}, callsession.NewRunCanceller(callFixtureRuns{f}), models.WithClock(f.Clock.Now))
		if err != nil {
			t.Fatal(err)
		}
		conversation, _, err := f.Convs.CreateConversation(f.Ctx, runtimeconversation.CreateConversationRequest{
			Scope: f.Scope, Owner: models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: looptest.FixtureAgent}, Title: "Chat", IdempotencyKey: "history-chat",
		})
		if err != nil {
			t.Fatal(err)
		}
		typed := f.PostIn(conversation.ID, looptest.FixtureUser, "Plan my trip to Lisbon in May.", "")
		f.MustStatus(f.DriveToRest(f.ChatRun(conversation, typed).ID, 3), models.AgentRunStatusCompleted)

		current, err := f.Convs.GetConversation(f.Ctx, f.Scope, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		ana := models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: looptest.FixtureUser}
		started, err := calls.Start(f.Ctx, callsession.StartRequest{
			Scope: f.Scope, ConversationID: conversation.ID, CallSessionID: "call-1", Kind: models.CallSessionCall, StartedBy: ana,
			ExpectedRevision: current.Revision,
			Line: callsession.Line{Sender: models.ConversationParticipant{Type: models.ConversationParticipantService, ID: models.VoiceCallCoordinatorParticipantID},
				Initiator: &ana, Content: "Voice call started.", ResponseMode: spokenturn.ResponseMode, RequiresResponse: true, IdempotencyKey: "call-1:start"},
		})
		if err != nil || started.Message == nil || started.Message.Message == nil {
			t.Fatalf("start call = %#v, %v", started, err)
		}
		f.MustStatus(f.DriveToRest(f.ChatRun(conversation, started.Message.Message).ID, 3), models.AgentRunStatusCompleted)

		current, err = f.Convs.GetConversation(f.Ctx, f.Scope, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		posted, err := calls.PostTurn(f.Ctx, callsession.TurnRequest{CallSessionID: "call-1", Message: runtimeconversation.PostChannelMessageRequest{
			Scope: f.Scope, ConversationID: conversation.ID, ExpectedRevision: current.Revision, Sender: ana, Intent: models.MessageIntentQuestion,
			Content: "What did we plan?", Audience: models.ConversationAudience{Kind: models.ConversationAudienceChannel}, IdempotencyKey: "turn-1",
		}})
		if err != nil || posted.Run == nil {
			t.Fatalf("post turn = %#v, %v", posted, err)
		}
		f.MustStatus(f.DriveToRest(posted.Run.ID, 3), models.AgentRunStatusCompleted)

		steps := f.Model.Calls(models.ModelStepPurposeStep)
		if len(steps) != 3 {
			t.Fatalf("model steps = %d, want the typed answer, the greeting and the turn", len(steps))
		}
		greeting, turn := steps[1], steps[2]
		for name, step := range map[string]models.ModelStepRequest{"greeting": greeting, "turn": turn} {
			for _, entry := range step.Entries {
				if entry.User != nil && strings.Contains(userText(entry), "Lisbon") {
					t.Fatalf("the %s step sent the chat before the call as history", name)
				}
			}
		}
		notes := strings.Join(looptest.StepView{Req: greeting}.Notes(), "\n")
		if !strings.Contains(notes, "Earlier in this chat, before the call") || !strings.Contains(notes, "Plan my trip to Lisbon") {
			t.Fatalf("greeting run context lacks the excerpts before the call: %s", notes)
		}
		// The turn starts with exactly the greeting's history, so the
		// provider's cached prefix carries.
		if len(turn.Entries) <= len(greeting.Entries) || !reflect.DeepEqual(viewIDs(turn.Entries[:len(greeting.Entries)]), viewIDs(greeting.Entries)) {
			t.Fatalf("turn history %v does not start with the greeting's %v", viewIDs(turn.Entries), viewIDs(greeting.Entries))
		}
	})
}

func userText(entry models.SessionEntryView) string {
	var text []string
	for _, part := range entry.User.Content {
		text = append(text, part.Text)
	}
	return strings.Join(text, " ")
}

func viewIDs(entries []models.SessionEntryView) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ID
	}
	return ids
}
