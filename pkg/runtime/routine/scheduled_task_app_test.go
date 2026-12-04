package routine_test

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/routine"
	"github.com/axiom-studio/openseal/pkg/runtime/routine/routinetest"
)

// A routine may keep an app of its Agent or a site from its own chat up to
// date; each occurrence is told which one to write to. Another Agent's app
// and a site from another chat are refused.
func TestScheduledTaskKeepsOnlyItsAgentsAppOrChatsSiteUpToDate(t *testing.T) {
	for _, kind := range []string{"sqlite"} {
		t.Run(kind, func(t *testing.T) {
			store := routinetest.NewFileStore(t, kind)
			run, _, _, args := routinetest.ScheduledTask(t, store)
			conversationID, _ := run.Context[models.ConversationRunConversationIDContextKey].(string)
			register := func(id string, owner models.ObjectiveOwner, conversation, artifactType string) {
				t.Helper()
				if err := store.(models.ArtifactStore).CreateArtifactVersion(t.Context(), &models.Artifact{
					ID: id, Version: 1, Scope: run.Scope, Name: "App.json", Type: artifactType, MediaType: "application/vnd.openseal.app+json",
					ContentRef: "ref-" + id, Digest: "sha256:" + strings.Repeat("a", 64), SizeBytes: 10, Classification: models.ArtifactClassificationInternal,
					Metadata:   map[string]interface{}{"conversationId": conversation},
					Provenance: models.ArtifactProvenance{Producer: models.ActivityActor{Type: "agent", ID: run.AssignedAgentID}, Owner: &owner, RunID: run.ID},
				}, 0); err != nil {
					t.Fatal(err)
				}
			}
			ours := "app-" + strings.Repeat("1", 64)
			register(ours, run.Owner, conversationID, "app")
			// An app belongs to its Agent, so one saved from another chat
			// with the same Agent works too.
			elsewhere := "app-" + strings.Repeat("2", 64)
			register(elsewhere, run.Owner, "another-chat", "app")
			register("app-"+strings.Repeat("3", 64), models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "someone-else"}, conversationID, "app")
			register("app-"+strings.Repeat("4", 64), run.Owner, conversationID, "page")

			withApp := func(appID string) map[string]interface{} {
				copy := map[string]interface{}{}
				for key, value := range args {
					copy[key] = value
				}
				copy["appId"] = appID
				return copy
			}
			_, task, _, err := routine.ResolveScheduledTaskCreate(t.Context(), store.(routine.RunbookActionStore), nil, routine.RoutineEventActions{}, run, "", withApp(ours))
			if err != nil || task.AppID != ours {
				t.Fatalf("own app: task=%#v err=%v", task, err)
			}
			// A project migrated to a site keeps working for its routines,
			// and create_task takes its id.
			properties := routine.RunbookManagementSkill().Actions[models.RunbookActionCreateTask].InputSchema["properties"].(map[string]interface{})
			if pattern := properties["appId"].(map[string]interface{})["pattern"]; pattern != `^(app|site)-[a-f0-9]{64}$` {
				t.Fatalf("create_task appId pattern %v", pattern)
			}
			site := "site-" + strings.Repeat("6", 64)
			register(site, run.Owner, conversationID, "site")
			_, siteTask, _, err := routine.ResolveScheduledTaskCreate(t.Context(), store.(routine.RunbookActionStore), nil, routine.RoutineEventActions{}, run, "", withApp(site))
			if err != nil || siteTask.SiteID != site || siteTask.AppID != "" {
				t.Fatalf("own site: task=%#v err=%v", siteTask, err)
			}
			if goal := routine.ActivationGoal(&models.RunbookActivation{Task: siteTask}, nil); !strings.Contains(goal, "keeps site "+site) {
				t.Fatalf("occurrence goal does not name the site: %q", goal)
			}
			if _, other, _, err := routine.ResolveScheduledTaskCreate(t.Context(), store.(routine.RunbookActionStore), nil, routine.RoutineEventActions{}, run, "", withApp(elsewhere)); err != nil || other.AppID != elsewhere {
				t.Fatalf("app saved from another chat: task=%#v err=%v", other, err)
			}
			register("site-"+strings.Repeat("7", 64), run.Owner, "another-chat", "site")
			goal := routine.ActivationGoal(&models.RunbookActivation{Task: task}, nil)
			if !strings.Contains(goal, ours) || !strings.Contains(goal, "database") {
				t.Fatalf("occurrence goal does not name the app: %q", goal)
			}
			for _, foreign := range []string{"site-" + strings.Repeat("7", 64), "app-" + strings.Repeat("3", 64), "app-" + strings.Repeat("4", 64), "app-" + strings.Repeat("5", 64), "site-1"} {
				if _, _, _, err := routine.ResolveScheduledTaskCreate(t.Context(), store.(routine.RunbookActionStore), nil, routine.RoutineEventActions{}, run, "", withApp(foreign)); err == nil {
					t.Fatalf("routine accepted app %s", foreign)
				}
			}
		})
	}
}
