package agentbuilder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runbook"
)

// sharedAgentRoutineKeyLength is the hex length of a routine key.
const sharedAgentRoutineKeyLength = 12

// exportSharedRoutines reads the Agent's scheduled routines: each
// non-retired objective it owns with each of its live schedule-triggered
// task activations. Event routines stay behind (their sources are the
// creator's own), as do run history, counters, cursors and conversations.
func (i *AgentInstaller) exportSharedRoutines(ctx context.Context, scope models.Scope, deploymentID string) ([]SharedAgentRoutine, error) {
	owner := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: deploymentID}
	objectives, err := i.store.ListObjectives(ctx, models.ObjectiveFilter{Scope: scope, Owner: &owner})
	if err != nil {
		return nil, err
	}
	routines := []SharedAgentRoutine{}
	for _, objective := range objectives {
		if objective == nil || objective.Status == models.ObjectiveStatusRetired {
			continue
		}
		activations, err := i.store.ListRunbookActivations(ctx, models.RunbookActivationFilter{
			Scope: scope, Owner: &owner, ObjectiveID: objective.ID,
			Statuses:     []models.RunbookActivationStatus{models.RunbookActivationActive, models.RunbookActivationPaused},
			TriggerKinds: []runbook.TriggerKind{runbook.TriggerSchedule},
		})
		if err != nil {
			return nil, err
		}
		scheduled := make([]*models.RunbookActivation, 0, len(activations))
		for _, activation := range activations {
			if activation != nil && activation.Task != nil && activation.Task.Event == nil && activation.Trigger.Schedule != nil {
				scheduled = append(scheduled, activation)
			}
		}
		for _, activation := range scheduled {
			// One schedule per objective is the norm (create_task); a second
			// one is told apart by its activation.
			seed := objective.ID
			if len(scheduled) > 1 {
				seed += "\x00" + activation.ID
			}
			routines = append(routines, sharedAgentRoutine(objective, activation, sharedAgentRoutineKey(seed)))
		}
	}
	sort.Slice(routines, func(a, b int) bool { return routines[a].Key < routines[b].Key })
	return routines, nil
}

func sharedAgentRoutine(objective *models.Objective, activation *models.RunbookActivation, key string) SharedAgentRoutine {
	grants := make([]SharedAgentRoutineGrant, 0, len(activation.Task.Grants))
	for _, grant := range activation.Task.Grants {
		grants = append(grants, SharedAgentRoutineGrant{Action: grant.Action, Label: grant.Label})
	}
	return SharedAgentRoutine{
		Key: key, Title: objective.Title, Goal: objective.Goal, SuccessCriteria: models.CloneJSONObject(objective.SuccessCriteria),
		Schedule: SharedAgentRoutineSchedule{Cron: activation.Trigger.Schedule.Cron, Timezone: activation.Trigger.Schedule.Timezone},
		Task:     SharedAgentRoutineTask{Goal: activation.Task.Goal, Grants: grants},
	}
}

// sharedAgentRoutineKey is a short stable key that does not reveal the
// source objective's id.
func sharedAgentRoutineKey(seed string) string {
	digest := sha256.Sum256([]byte("shared-agent-routine\x00" + seed))
	return "r" + hex.EncodeToString(digest[:])[:sharedAgentRoutineKeyLength]
}
