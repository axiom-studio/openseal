package agentrun_test

import (
	"context"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// filterRecordingActions records the filters it is listed with.
type filterRecordingActions struct {
	models.ActionStore
	filters []models.ActionFilter
}

func (s *filterRecordingActions) ListActionCalls(_ context.Context, filter models.ActionFilter) ([]*models.ActionCall, error) {
	s.filters = append(s.filters, filter)
	return []*models.ActionCall{{ID: "call-1", Output: map[string]interface{}{"ok": true}}}, nil
}

func TestRunActionOutcomesLeaveTheImagesOut(t *testing.T) {
	store := &filterRecordingActions{}
	scope := models.Scope{Kind: "tenant", ID: "4"}
	if _, err := agentrun.ListRunActionOutcomes(context.Background(), store, scope, "run-1"); err != nil {
		t.Fatalf("ListRunActionOutcomes: %v", err)
	}
	if _, err := agentrun.ListAllRunActionHistory(context.Background(), store, scope, "run-1"); err != nil {
		t.Fatalf("ListAllRunActionHistory: %v", err)
	}
	if len(store.filters) != 2 {
		t.Fatalf("filters = %+v", store.filters)
	}
	outcomes, history := store.filters[0], store.filters[1]
	if !outcomes.WithoutModelMedia || history.WithoutModelMedia {
		t.Fatalf("WithoutModelMedia = %v (outcomes), %v (history)", outcomes.WithoutModelMedia, history.WithoutModelMedia)
	}
	for _, filter := range store.filters {
		if filter.RunID != "run-1" || filter.Scope != scope || len(filter.Status) == 0 || filter.Limit == 0 {
			t.Fatalf("filter = %+v", filter)
		}
	}
}

func TestDropModelMediaKeepsTheOutcome(t *testing.T) {
	call := &models.ActionCall{Output: map[string]interface{}{
		"status":                      "ok",
		models.ActionOutputModelMedia: map[string]interface{}{"contentBase64": "aGVsbG8="},
	}}
	models.DropModelMedia([]*models.ActionCall{call, nil, {}})
	if _, ok := call.Output[models.ActionOutputModelMedia]; ok || call.Output["status"] != "ok" {
		t.Fatalf("output = %v", call.Output)
	}
}
