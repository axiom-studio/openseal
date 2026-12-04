package models

import (
	"strings"
	"testing"
)

func TestScheduledTaskCloneCopiesEventTrigger(t *testing.T) {
	original := &ScheduledAgentTask{
		Goal: "Summarize the new message.", ConversationID: "conversation-1", SourceMessageID: "message-1", CreatedBy: "user-1",
		Event: &RoutineEventTrigger{
			Kind: RoutineEventCalendar, SourceRef: RoutineGoogleSourceRef("user-1", "google-sub"), SourceLabel: "your calendar", MaxPerHour: 20,
			Filter:   []RoutineEventCondition{{Field: "title", Op: RoutineFilterOneOf, Values: []string{"Standup", "Review"}}},
			Calendar: &RoutineCalendarTiming{On: RoutineCalendarStartsIn, Minutes: 15},
			Webhook:  &RoutineWebhook{HookID: "hk_abc"},
		},
	}
	clone := CloneScheduledAgentTask(original)
	clone.Event.Filter[0].Values[0] = "Changed"
	clone.Event.Calendar.Minutes = 30
	clone.Event.Webhook.HookID = "hk_changed"
	clone.Event.SourceLabel = "changed"
	if original.Event.Filter[0].Values[0] != "Standup" || original.Event.Calendar.Minutes != 15 || original.Event.Webhook.HookID != "hk_abc" || original.Event.SourceLabel != "your calendar" {
		t.Fatalf("clone shares event trigger state: %#v", original.Event)
	}
	invalid := CloneScheduledAgentTask(original)
	invalid.Event.Webhook = nil
	invalid.Event.MaxPerHour = 0
	if err := invalid.Validate(); err == nil {
		t.Fatal("scheduled task accepted an invalid event trigger")
	}
}

func TestScheduledTaskAcceptsAppAndSiteIDs(t *testing.T) {
	task := func(id string) *ScheduledAgentTask {
		return &ScheduledAgentTask{Goal: "Refresh the prices.", ConversationID: "conversation-1", SourceMessageID: "message-1", AppID: id}
	}
	for _, id := range []string{"", "app-" + strings.Repeat("a", 64), "site-" + strings.Repeat("b", 64)} {
		if err := task(id).Validate(); err != nil {
			t.Fatalf("%q refused: %v", id, err)
		}
	}
	for _, id := range []string{"app-1", "site-" + strings.Repeat("B", 64), "public-site-" + strings.Repeat("a", 64), "page-" + strings.Repeat("a", 64)} {
		if err := task(id).Validate(); err == nil {
			t.Fatalf("%q accepted", id)
		}
	}
}

func TestScheduledTaskSiteIDIsItsOwnField(t *testing.T) {
	site, app := "site-"+strings.Repeat("c", 64), "app-"+strings.Repeat("d", 64)
	task := &ScheduledAgentTask{Goal: "Refresh the prices.", ConversationID: "conversation-1", SourceMessageID: "message-1", SiteID: site}
	if err := task.Validate(); err != nil || task.ProjectID() != site {
		t.Fatalf("site refused: %v (project %q)", err, task.ProjectID())
	}
	if task.AppID = app; task.Validate() == nil {
		t.Fatal("both appId and siteId accepted")
	}
	task.AppID, task.SiteID = "", app
	if task.Validate() == nil {
		t.Fatal("siteId took an app id")
	}
	task.AppID, task.SiteID = app, ""
	if task.ProjectID() != app {
		t.Fatalf("project %q", task.ProjectID())
	}
}
