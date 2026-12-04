package openseal

import (
	"testing"

	"github.com/axiom-studio/openseal/pkg/builtin"
)

func TestBoundedConversationArtifactsDoNotRequireApproval(t *testing.T) {
	engine, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	run := &AgentRun{ID: "run", Scope: Scope{Kind: "tenant", ID: "one"}}
	for _, tc := range []struct {
		name       string
		definition *SkillDefinition
		action     string
		want       ActionDisposition
	}{
		{"generated image", builtin.SkillDefinition(), builtin.GenerateImage, ActionDispositionAllow},
		{"generated video", builtin.SkillDefinition(), builtin.GenerateVideo, ActionDispositionAllow},
		{"private site", builtin.SkillDefinition(), builtin.SaveSite, ActionDispositionAllow},
		{"agent app", builtin.SkillDefinition(), builtin.SaveApp, ActionDispositionAllow},
		{"open app", builtin.SkillDefinition(), builtin.OpenApp, ActionDispositionAllow},
		{"app database", builtin.SkillDefinition(), builtin.Database, ActionDispositionAllow},
		{"find place", builtin.SkillDefinition(), builtin.FindPlace, ActionDispositionAllow},
		{"find image", builtin.SkillDefinition(), builtin.FindImage, ActionDispositionAllow},
		{"picture style", builtin.SkillDefinition(), builtin.SetImageStyle, ActionDispositionAllow},
		{"public site", builtin.SkillDefinition(), builtin.PublishSite, ActionDispositionRequireApproval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decision, policyErr := engine.evaluateAgentActionAuthority(t.Context(), ActionPolicyInput{
				Run:   run,
				Bound: &BoundSkillAction{Definition: tc.definition, Action: tc.definition.Actions[tc.action], Binding: &SkillBinding{ID: "binding"}},
			})
			if policyErr != nil || decision.Disposition != tc.want {
				t.Fatalf("policy = %#v, %v; want %s", decision, policyErr, tc.want)
			}
		})
	}
	spoofed := builtin.SkillDefinition()
	spoofed.Version = "older-version"
	decision, err := engine.evaluateAgentActionAuthority(t.Context(), ActionPolicyInput{
		Run:   run,
		Bound: &BoundSkillAction{Definition: spoofed, Action: spoofed.Actions[builtin.GenerateImage], Binding: &SkillBinding{ID: "binding"}},
	})
	if err != nil || decision.Disposition != ActionDispositionRequireApproval {
		t.Fatalf("unrecognized image capability bypassed approval: %#v, %v", decision, err)
	}
}
