package conversationrun

import (
	"context"

	"github.com/axiom-studio/openseal/pkg/models"
)

// summaryUpdateScan bounds the newest tool entries and commentary events
// summaryUpdateID reads (one step's calls).
const summaryUpdateScan = 32

// summaryUpdateID is the update that already said the short version of
// the answer final is about to post (ChannelMessage.SummaryUpdateID), or
// "". The rule is the Run's own record, so no client has to guess: the step
// right before the final step did nothing but report progress
// (turn_report_progress, every call completed) and one of those reports
// went out as an update (turn.commentary). The answer is then the full
// version of what the person just heard; a call speaks the update and only
// posts the answer. Any other work in that step, a result read after the
// update for instance, means the update did not say the answer, so the
// answer is spoken as usual.
func (h *conversationFinalHandler) summaryUpdateID(ctx context.Context, run *models.AgentRun, final *models.AgentTurn) (string, error) {
	if final == nil || final.Sequence < 2 || h.sessions == nil || h.runner.runStore == nil {
		return "", nil
	}
	entries, err := h.sessions.ListAgentSessionEntries(ctx, models.SessionEntryFilter{
		Scope: run.Scope, RunID: run.ID, Types: []models.SessionEntryType{models.SessionEntryTool}, Descending: true, Limit: summaryUpdateScan,
	})
	if err != nil {
		return "", err
	}
	reports := map[string]bool{}
	for _, entry := range entries {
		if entry == nil || entry.Tool == nil || entry.Step != final.Sequence-1 {
			continue
		}
		if entry.Tool.Name != string(models.ControlToolReportProgress) || entry.State != models.ToolEntryCompleted {
			return "", nil
		}
		reports[entry.ID] = true
	}
	if len(reports) == 0 {
		return "", nil
	}
	events, err := h.runner.runStore.ListActivity(ctx, models.ActivityFilter{
		Scope: run.Scope, RunID: run.ID, EventTypes: []string{"turn.commentary"}, Descending: true, Limit: summaryUpdateScan,
	})
	if err != nil {
		return "", err
	}
	for _, event := range events {
		if entryID, _ := event.Payload["entryId"].(string); reports[entryID] {
			return event.ID, nil
		}
	}
	return "", nil
}
