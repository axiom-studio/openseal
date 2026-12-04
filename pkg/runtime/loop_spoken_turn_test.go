package runtime

import (
	"context"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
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
// spoken Run's steps carry the spoken reply rules and no visual format, ask
// routing for speed and start from the read-only tools, with the writes
// still loadable; a typed chat's steps have none of it.
func TestSpokenTurnModuleShapesOnlySpokenRuns(t *testing.T) {
	looptest.EachStore(t, "spoken_turn_module", func(t *testing.T, store models.KernelStore) {
		read, write := modelstep.HostToolName(workspace.OperationReadFile), modelstep.HostToolName(workspace.OperationWriteFile)

		typed := spokenTurnStep(t, store, "")
		if hasSection(typed, "spoken_rules") || typed.Routing != nil || !hasSection(typed, modelstep.LoopSectionAnswerFormat) {
			t.Fatalf("typed chat sections %#v, routing %#v", typed.System.Sections, typed.Routing)
		}
		if names := toolNames(typed); !names[read] || !names[write] {
			t.Fatalf("typed chat tools = %v, want every host tool", names)
		}

		spoken := spokenTurnStep(t, store, spokenturn.ResponseMode)
		// The spoken rules own the speak-first wording: there is no
		// separate section for it in either kind of Run.
		if hasSection(typed, "speak_first") || hasSection(spoken, "speak_first") {
			t.Fatal("a step has a speak_first section")
		}
		if !hasSection(spoken, "spoken_rules") || hasSection(spoken, modelstep.LoopSectionAnswerFormat) {
			t.Fatalf("spoken sections = %#v", spoken.System.Sections)
		}
		if spoken.Routing == nil || spoken.Routing.Priority != "speed" {
			t.Fatalf("spoken routing = %#v, want the speed preset", spoken.Routing)
		}
		names := toolNames(spoken)
		if !names[read] || names[write] || !names[modelstep.LoadCapabilitiesTool] {
			t.Fatalf("spoken tools = %v, want reads pinned and writes loadable", names)
		}
		if len(spoken.Tools) >= len(typed.Tools) {
			t.Fatalf("spoken surface has %d tools, typed %d", len(spoken.Tools), len(typed.Tools))
		}
	})
}
