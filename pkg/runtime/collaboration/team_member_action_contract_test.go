package collaboration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// A binding held on an older supported version still runs update_member;
// whether that version has the action is up to its bound definition.
func TestTeamMemberActionRunsAtEverySupportedVersion(t *testing.T) {
	for version, want := range map[string]bool{"2.3.0": true, "2.2.0": true, "2.1.0": true, "2.0.0": true, "1.0.0": false} {
		if got := models.IsSupportedTeamManagementSkillVersion(version); got != (version != "1.0.0") {
			t.Errorf("IsSupportedTeamManagementSkillVersion(%s) = %v", version, got)
		}
		definition := TeamManagementSkill()
		definition.Version = version
		bound := &skill.BoundAction{Definition: definition, Action: definition.Actions[models.TeamActionUpdateMember]}
		if got := isTeamMemberAction(bound); got != want {
			t.Errorf("isTeamMemberAction(%s) = %v", version, got)
		}
	}
	encoded, err := json.Marshal(TeamManagementSkill())
	if err != nil || strings.Contains(strings.ToLower(string(encoded)), "role") {
		t.Fatalf("openseal.teams still mentions roles: %s, %v", encoded, err)
	}
}
