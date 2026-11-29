package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/skill"
	kernelteam "github.com/axiom-studio/openseal/pkg/team"
)

// chatRosterTeams serves one Team deployment through both Team catalog shapes.
type chatRosterTeams struct {
	team *kernelteam.Deployment
	err  error
}

func (c chatRosterTeams) GetTeamDeployment(_ context.Context, scope capability.ScopeReference, id string) (*kernelteam.Deployment, error) {
	if c.err != nil {
		return nil, c.err
	}
	if c.team == nil || c.team.ID != id || c.team.Scope != scope {
		return nil, kernelteam.ErrDeploymentNotFound
	}
	return c.team, nil
}

func (c chatRosterTeams) GetDeployment(ctx context.Context, scope skill.ScopeReference, id string) (*kernelteam.Deployment, error) {
	return c.GetTeamDeployment(ctx, scope, id)
}

func chatRosterTeam(scope models.Scope, members ...string) *kernelteam.Deployment {
	team := &kernelteam.Deployment{ID: "crew", Scope: capability.ScopeReference{Kind: scope.Kind, ID: scope.ID}, Status: kernelteam.DeploymentActive}
	for _, member := range members {
		team.Roster = append(team.Roster, kernelteam.RosterAssignment{ID: member, AgentDeploymentID: member})
	}
	return team
}

// A chat's roster is its owning Agent, or its owning Team's active members.
func TestAgentOnChatRoster(t *testing.T) {
	ctx, scope := context.Background(), models.Scope{Kind: "tenant", ID: "roster"}
	agentChat := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "own"}
	teamChat := models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "crew"}
	team := chatRosterTeam(scope, "member")
	teams := chatRosterTeams{team: team}
	for _, test := range []struct {
		name  string
		teams models.TeamRosterReader
		owner models.ObjectiveOwner
		agent string
		want  bool
	}{
		{"agent chat owner", nil, agentChat, "own", true},
		{"agent chat other Agent", teams, agentChat, "member", false},
		{"agent chat empty Agent", nil, agentChat, "", false},
		{"team member", teams, teamChat, "member", true},
		{"padded team member", teams, teamChat, " member", false},
		{"team outsider", teams, teamChat, "outsider", false},
		{"team without catalog", nil, teamChat, "member", false},
		{"missing team", teams, models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "other"}, "member", false},
		{"team in another scope", chatRosterTeams{team: chatRosterTeam(models.Scope{Kind: "tenant", ID: "other"}, "member")}, teamChat, "member", false},
		{"unknown owner", teams, models.ObjectiveOwner{Type: "person", ID: "member"}, "member", false},
	} {
		got, err := models.AgentOnChatRoster(ctx, test.teams, scope, test.owner, test.agent)
		if err != nil || got != test.want {
			t.Fatalf("%s = %v, %v", test.name, got, err)
		}
	}
	team.Status = kernelteam.DeploymentPaused
	if got, err := models.AgentOnChatRoster(ctx, teams, scope, teamChat, "member"); err != nil || got {
		t.Fatalf("paused Team member = %v, %v", got, err)
	}
	failure := errors.New("store down")
	if _, err := models.AgentOnChatRoster(ctx, chatRosterTeams{err: failure}, scope, teamChat, "member"); !errors.Is(err, failure) {
		t.Fatalf("store error = %v", err)
	}
}

// Objective activity on a Team-owned item names the member that acted.
func TestOwnedItemActivityNamesTheActingMember(t *testing.T) {
	member := models.ActivityActor{Type: "agent", ID: "harp"}
	team := models.ObjectiveOwner{Type: models.OwnerTypeTeam, ID: "crew"}
	if event := models.ObjectiveActivityEvent(&models.Objective{ID: "o", Owner: team}, member, "", "objective.updated", "Updated", time.Time{}, nil); event.AgentID != "harp" || event.TeamID != "crew" {
		t.Fatalf("Team objective event = %q / %q", event.AgentID, event.TeamID)
	}
	if event := models.ObjectiveActivityEvent(&models.Objective{ID: "o", Owner: team}, models.ActivityActor{Type: "user", ID: "operator"}, "", "objective.updated", "Updated", time.Time{}, nil); event.AgentID != "" {
		t.Fatalf("person's Team objective event names Agent %q", event.AgentID)
	}
}
