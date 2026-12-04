package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/appproject"
	"github.com/axiom-studio/openseal/pkg/capability"
)

func testApp(deploymentID, name string) AgentApp {
	return AgentApp{ID: appproject.AppID(deploymentID, name), Name: name, Title: strings.ToUpper(name[:1]) + name[1:]}
}

func TestDefinitionValidatesApps(t *testing.T) {
	tracker := testApp("operator-prod", "tracker")
	tooMany := make([]AgentApp, MaxAgentApps+1)
	for index := range tooMany {
		tooMany[index] = testApp("operator-prod", fmt.Sprintf("a%d", index))
	}
	for name, testCase := range map[string]struct {
		apps    []AgentApp
		wantErr string
	}{
		"valid":           {apps: []AgentApp{tracker, testApp("operator-prod", "plant-log")}},
		"site id":         {apps: []AgentApp{{ID: "site-" + strings.Repeat("a", 64), Name: "tracker", Title: "Tracker"}}, wantErr: "app-<64 hex>"},
		"short id":        {apps: []AgentApp{{ID: "app-123", Name: "tracker", Title: "Tracker"}}, wantErr: "app-<64 hex>"},
		"upper case name": {apps: []AgentApp{{ID: tracker.ID, Name: "Tracker", Title: "Tracker"}}, wantErr: "name"},
		"nested name":     {apps: []AgentApp{{ID: tracker.ID, Name: "a/b", Title: "Tracker"}}, wantErr: "name"},
		"duplicate id":    {apps: []AgentApp{tracker, {ID: tracker.ID, Name: "other", Title: "Other"}}, wantErr: "twice"},
		"duplicate name":  {apps: []AgentApp{tracker, {ID: testApp("x", "y").ID, Name: "tracker", Title: "Other"}}, wantErr: "twice"},
		"empty title":     {apps: []AgentApp{{ID: tracker.ID, Name: "tracker", Title: " "}}, wantErr: "title"},
		"two-line title":  {apps: []AgentApp{{ID: tracker.ID, Name: "tracker", Title: "a\nb"}}, wantErr: "title"},
		"long title":      {apps: []AgentApp{{ID: tracker.ID, Name: "tracker", Title: strings.Repeat("t", 301)}}, wantErr: "title"},
		"too many":        {apps: tooMany, wantErr: "at most"},
	} {
		t.Run(name, func(t *testing.T) {
			definition := testDefinition("1.0.0", capability.RiskLevelWrite, 1)
			definition.Apps = testCase.apps
			err := definition.Validate()
			if testCase.wantErr == "" {
				if err != nil {
					t.Fatalf("valid apps rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("error = %v, want it to mention %q", err, testCase.wantErr)
			}
		})
	}
}

// Apps travel with an exported Agent like its commands.
func TestManifestRoundTripKeepsApps(t *testing.T) {
	definition := testDefinition("1.0.0", capability.RiskLevelWrite, 1)
	definition.Apps = []AgentApp{testApp("operator-prod", "tracker")}
	manifest, err := ExportManifest(ManifestExportRequest{Definition: definition, Metadata: ManifestMetadata{ID: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := EncodeManifestYAML(manifest)
	if err != nil || !strings.Contains(string(encoded), "apps:") {
		t.Fatalf("manifest YAML lacks apps: %v\n%s", err, encoded)
	}
	decoded, err := DecodeManifestYAML(encoded)
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := CompileManifest(decoded, "operator", DefinitionProvenance{})
	if err != nil {
		t.Fatal(err)
	}
	if len(compiled.Apps) != 1 || compiled.Apps[0] != definition.Apps[0] {
		t.Fatalf("compiled apps = %#v", compiled.Apps)
	}
}

func appRegistry(t *testing.T, policy AmendmentPolicy) (*Registry, capability.ScopeReference, *AgentDeployment) {
	t.Helper()
	registry := NewRegistry()
	definition := testDefinition("1.0.0", capability.RiskLevelWrite, 1)
	definition.Amendments = policy
	if _, err := registry.RegisterDefinition(context.Background(), definition); err != nil {
		t.Fatal(err)
	}
	scope := capability.ScopeReference{Kind: "tenant", ID: "one"}
	deployment, _, err := registry.CreateDeployment(context.Background(), &AgentDeployment{
		ID: "operator-prod", Scope: scope, DefinitionID: "operator", ActiveVersion: "1.0.0", DisplayName: "Operator", Environment: "production",
		Capacity: DeploymentCapacity{MaxConcurrentRuns: 1, MaxQueuedRuns: 1}, RolloutStatus: RolloutActive,
	}, "user", "admin", "initial activation")
	if err != nil {
		t.Fatal(err)
	}
	return registry, scope, deployment
}

// An app's first save amends the definition, even of an Agent that may not
// propose its own amendments; saving it again changes nothing.
func TestAddAppsAmendsTheDefinitionOnce(t *testing.T) {
	registry, scope, deployment := appRegistry(t, AmendmentPolicy{})
	tracker := testApp(deployment.ID, "tracker")
	request := AddAppsRequest{Scope: scope, DeploymentID: deployment.ID, Apps: []AgentApp{tracker}, ActorType: "user", ActorID: "ana"}
	added, err := registry.AddApps(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if added.ActiveVersion == "1.0.0" || added.Revision != deployment.Revision+1 {
		t.Fatalf("deployment = %#v", added)
	}
	definition, err := registry.GetDefinition(context.Background(), "operator", added.ActiveVersion)
	if err != nil || len(definition.Apps) != 1 || definition.Apps[0] != tracker {
		t.Fatalf("definition apps = %#v, %v", definition, err)
	}
	amendments, _ := registry.ListAmendments(context.Background(), scope, deployment.ID)
	if len(amendments) != 1 || amendments[0].Status != AmendmentActivated || len(amendments[0].Changes) != 1 || amendments[0].Changes[0].Field != "apps" {
		t.Fatalf("amendments = %#v", amendments)
	}

	again, err := registry.AddApps(context.Background(), request)
	if err != nil || again.ActiveVersion != added.ActiveVersion || again.Revision != added.Revision {
		t.Fatalf("a second save must leave the definition alone: %#v, %v", again, err)
	}
	renamed := AgentApp{ID: testApp("someone-else", "tracker").ID, Name: "tracker", Title: "Tracker"}
	if _, err := registry.AddApps(context.Background(), AddAppsRequest{Scope: scope, DeploymentID: deployment.ID, Apps: []AgentApp{renamed}, ActorType: "user", ActorID: "ana"}); err == nil || !strings.Contains(err.Error(), "already has an app named") {
		t.Fatalf("a name under another id must be refused: %v", err)
	}

	// A shared copy's apps arrive together in one version.
	copied, err := registry.AddApps(context.Background(), AddAppsRequest{Scope: scope, DeploymentID: deployment.ID, ActorType: "host", ActorID: "shared-agent",
		Apps: []AgentApp{testApp(deployment.ID, "garden"), testApp(deployment.ID, "notes")}})
	if err != nil || copied.Revision != added.Revision+1 {
		t.Fatalf("copied apps: %#v, %v", copied, err)
	}
	definition, _ = registry.GetDefinition(context.Background(), "operator", copied.ActiveVersion)
	if len(definition.Apps) != 3 || definition.Apps[2].Name != "notes" {
		t.Fatalf("definition apps = %#v", definition.Apps)
	}
}

func TestAddAppsRefusesWhatItCannotAdd(t *testing.T) {
	registry, scope, deployment := appRegistry(t, AmendmentPolicy{RequiresApproval: true, ApproverPrincipals: []string{"user:admin"}})
	request := AddAppsRequest{Scope: scope, DeploymentID: deployment.ID, Apps: []AgentApp{testApp(deployment.ID, "tracker")}, ActorType: "user", ActorID: "ana"}
	if _, err := registry.AddApps(context.Background(), request); err == nil || !strings.Contains(err.Error(), "requires approval") {
		t.Fatalf("an approval-gated definition must say why: %v", err)
	}
	request.ActorType = "agent"
	if _, err := registry.AddApps(context.Background(), request); err == nil {
		t.Fatal("an Agent that may not propose amendments added an app as itself")
	}
	request.ActorType, request.ActorID = "", ""
	if _, err := registry.AddApps(context.Background(), request); err == nil {
		t.Fatal("an app was added without an actor")
	}
	request.ActorType, request.ActorID = "user", "ana"
	request.DeploymentID = "missing"
	if _, err := registry.AddApps(context.Background(), request); !errors.Is(err, ErrDeploymentNotFound) {
		t.Fatalf("missing deployment: %v", err)
	}
}
