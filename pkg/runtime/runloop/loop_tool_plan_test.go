package runloop

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

func TestPlanToolEntriesStampsSupersession(t *testing.T) {
	x := newToolExecFixture(t, agentrun.ControlAuthority{})
	snapshot := governedModelAction("browser.snapshot", "snapshot", capability.SideEffectRead, capability.RiskLevelRead)
	snapshot.SkillID, snapshot.BindingID = "browser", "browser-binding"
	snapshot.Supersedes = &capability.ResultSupersession{KeyFields: []string{"sessionId", "tab"}}
	status := governedModelAction(governedStatus, "status", capability.SideEffectRead, capability.RiskLevelRead)
	x.binding.ModelActions = []capability.ModelAction{snapshot, status}

	step := x.step("step-1", models.AgentTurnStatusRunning,
		toolCall("call-snapshot", "action_browser_snapshot", `{"environment":"a"}`),
		toolCall("call-status", "action_release_status", `{"environment":"a"}`))

	stamped := x.entry(step.entries[0]).Tool.Supersession
	if stamped == nil || stamped.Group != "browser.snapshot@browser-binding" || stamped.Action != "snapshot" ||
		strings.Join(stamped.KeyFields, ",") != "sessionId,tab" {
		t.Fatalf("snapshot supersession = %#v", stamped)
	}
	if got := x.entry(step.entries[1]).Tool.Supersession; got != nil {
		t.Fatalf("an action without supersedes was stamped: %#v", got)
	}

	snapshot.Supersedes.KeyFields[0] = "changed"
	if step.entries[0].Tool.Supersession.KeyFields[0] != "sessionId" {
		t.Fatal("the entry shares the action's key fields")
	}
}

func TestToolSupersessionGroupsBindingToolsApart(t *testing.T) {
	action := &capability.ModelAction{
		SkillID: "api", Action: "api-read", BindingID: "b1",
		Supersedes:  &capability.ResultSupersession{KeyFields: []string{"id"}},
		BindingTool: &capability.ModelActionBindingTool{Name: "get_page"},
	}
	if got := toolSupersession(action); got == nil || got.Group != "api.api-read/get_page@b1" {
		t.Fatalf("binding tool supersession = %#v", got)
	}
	if toolSupersession(nil) != nil || toolSupersession(&capability.ModelAction{SkillID: "api"}) != nil {
		t.Fatal("an action without supersedes was stamped")
	}
}

func TestToolSupersessionSharesADeclaredGroup(t *testing.T) {
	screenshot := &capability.ModelAction{SkillID: "openseal.computer", Action: "screenshot", BindingID: "b1",
		Supersedes: &capability.ResultSupersession{KeyFields: []string{"display"}, Group: "screen"}}
	click := &capability.ModelAction{SkillID: "openseal.computer", Action: "click", BindingID: "b1",
		Supersedes: &capability.ResultSupersession{KeyFields: []string{"display"}, Group: "screen", ImagesOnly: true}}
	shot, clicked := toolSupersession(screenshot), toolSupersession(click)
	if shot.Group != "openseal.computer:screen@b1" || clicked.Group != shot.Group {
		t.Fatalf("groups = %q, %q; want one shared group", shot.Group, clicked.Group)
	}
	if clicked.Action != "click" || !clicked.ImagesOnly || shot.ImagesOnly {
		t.Fatalf("click supersession = %#v", clicked)
	}
}
