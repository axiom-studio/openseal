package skill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCatalogBindsSourceVariantsWithoutChangingModelIdentity(t *testing.T) {
	ctx := context.Background()
	catalog := NewCatalog()
	identities := []string{"catalog::@alice/release", "catalog::@bob/release"}
	for index, identity := range identities {
		definition := testSkillDefinition()
		definition.Source = &SourceProvenance{Identity: identity, Format: "openclaw.skill.v1", Publisher: []string{"alice", "bob"}[index]}
		definition.Prompt = &PromptModule{Instructions: "Use the publisher-qualified release guidance.", UserInvocable: true}
		if err := catalog.Register(ctx, definition); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := catalog.GetDefinition(ctx, "release", "1.0.0"); !errors.Is(err, ErrDefinitionAmbiguous) {
		t.Fatalf("unqualified colliding definition lookup = %v", err)
	}
	scope := ScopeReference{Kind: "tenant", ID: "one"}
	for index, identity := range identities {
		if err := catalog.Bind(ctx, &Binding{
			ID: []string{"alice", "bob"}[index], Scope: scope, DeploymentID: "operator",
			SkillID: "release", SkillVersion: "1.0.0", SourceIdentity: identity,
			AllowedActions: []string{"deploy"}, EnablePrompt: true, MaximumRisk: RiskLevelProduction,
			Credentials: map[string]CredentialReference{"git": {Kind: "git-token", ID: "opaque-" + identity}}, Revision: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	actions, err := catalog.ListModelActions(ctx, scope, "operator")
	if err != nil || len(actions) != 2 || actions[0].Name != "release.deploy" || actions[1].Name != "release.deploy" {
		t.Fatalf("model actions = %#v, %v", actions, err)
	}
	encoded, err := json.Marshal(actions)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range append(identities, "opaque-catalog") {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("model actions leaked source or credential identity %q: %s", forbidden, encoded)
		}
	}
	for index, bindingID := range []string{"alice", "bob"} {
		bound, err := catalog.Resolve(ctx, scope, "operator", "release", "1.0.0", "deploy", BindingReference{ID: bindingID, Revision: 1})
		if err != nil || DefinitionSourceIdentity(bound.Definition) != identities[index] {
			t.Fatalf("exact action %s = %#v, %v", bindingID, bound, err)
		}
		prompt, err := catalog.ResolveExactPrompt(ctx, scope, "operator", "release", "1.0.0", BindingReference{ID: bindingID, Revision: 1})
		if err != nil || prompt == nil || prompt.Instructions == "" {
			t.Fatalf("exact prompt %s = %#v, %v", bindingID, prompt, err)
		}
	}
	if _, err := catalog.ResolvePrompt(ctx, scope, "operator", "release", "1.0.0"); !errors.Is(err, ErrBindingAmbiguous) {
		t.Fatalf("unqualified colliding prompt = %v", err)
	}
	if err := catalog.Bind(ctx, &Binding{
		ID: "ambiguous", Scope: scope, DeploymentID: "operator", SkillID: "release", SkillVersion: "1.0.0",
		AllowedActions: []string{"deploy"}, MaximumRisk: RiskLevelProduction,
		Credentials: map[string]CredentialReference{"git": {Kind: "git-token", ID: "opaque"}}, Revision: 1,
	}); !errors.Is(err, ErrDefinitionAmbiguous) {
		t.Fatalf("unqualified colliding binding = %v", err)
	}
}

func TestCatalogProducesModelSafeScopedActions(t *testing.T) {
	catalog := NewCatalog()
	definition := testSkillDefinition()
	if err := catalog.Register(context.Background(), definition); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.GetDefinition(context.Background(), definition.ID, definition.Version)
	if err != nil || loaded == definition || loaded.ID != definition.ID {
		t.Fatalf("immutable definition lookup = %#v, %v", loaded, err)
	}
	scope := ScopeReference{Kind: "tenant", ID: "one"}
	binding := &Binding{
		ID: "binding", Scope: scope, DeploymentID: "operator", SkillID: definition.ID,
		SkillVersion: definition.Version, AllowedActions: []string{"deploy"}, MaximumRisk: RiskLevelProduction,
		ArgumentRestrictions: map[string]map[string]ArgumentRule{
			"deploy": {"environment": {Enum: []interface{}{"staging"}}},
		},
		Credentials: map[string]CredentialReference{"git": {Kind: "git-token", ID: "secret-credential-id"}}, Revision: 1,
	}
	if err := catalog.Bind(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	actions, err := catalog.ListModelActions(context.Background(), scope, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 || actions[0].Name != "release.deploy" {
		t.Fatalf("unexpected model actions: %#v", actions)
	}
	if actions[0].BindingID != binding.ID || actions[0].BindingRevision != binding.Revision || actions[0].SemanticArguments["target"] != "environment" {
		t.Fatalf("action did not preserve its exact secret-safe binding projection: %#v", actions[0])
	}
	encoded, err := json.Marshal(actions)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-credential-id") || strings.Contains(string(encoded), "credentials") || strings.Contains(string(encoded), "endpoint") {
		t.Fatalf("model catalog leaked runtime binding data: %s", encoded)
	}
	other, err := catalog.ListModelActions(context.Background(), ScopeReference{Kind: "tenant", ID: "two"}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Fatalf("cross-scope actions leaked: %#v", other)
	}
}

func TestCatalogResolvesAnExactBindingAndRejectsStaleSelection(t *testing.T) {
	catalog := NewCatalog()
	definition := testSkillDefinition()
	if err := catalog.Register(context.Background(), definition); err != nil {
		t.Fatal(err)
	}
	scope := ScopeReference{Kind: "tenant", ID: "one"}
	for _, id := range []string{"primary", "secondary"} {
		if err := catalog.Bind(context.Background(), &Binding{
			ID: id, Scope: scope, DeploymentID: "operator", SkillID: definition.ID, SkillVersion: definition.Version,
			AllowedActions: []string{"deploy"}, MaximumRisk: RiskLevelProduction,
			Credentials: map[string]CredentialReference{"git": {Kind: "git-token", ID: id + "-credential"}}, Revision: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	actions, err := catalog.ListModelActions(context.Background(), scope, "operator")
	if err != nil || len(actions) != 2 {
		t.Fatalf("actions = %#v, %v", actions, err)
	}
	if _, err := catalog.Resolve(context.Background(), scope, "operator", definition.ID, definition.Version, "deploy"); !errors.Is(err, ErrBindingAmbiguous) {
		t.Fatalf("unqualified action with multiple bindings = %v", err)
	}
	selected, err := catalog.Resolve(context.Background(), scope, "operator", definition.ID, definition.Version, "deploy", BindingReference{ID: "secondary", Revision: 1})
	if err != nil || selected.Binding.ID != "secondary" {
		t.Fatalf("selected = %#v, %v", selected, err)
	}
	if _, err := catalog.Resolve(context.Background(), scope, "operator", definition.ID, definition.Version, "deploy", BindingReference{ID: "secondary", Revision: 2}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale selection error = %v", err)
	}
}

func TestCatalogDisabledBindingHidesCapabilities(t *testing.T) {
	catalog := NewCatalog()
	definition := testSkillDefinition()
	if err := catalog.Register(context.Background(), definition); err != nil {
		t.Fatal(err)
	}
	binding := &Binding{
		ID: "binding", Scope: ScopeReference{Kind: "tenant", ID: "one"}, DeploymentID: "operator",
		SkillID: definition.ID, SkillVersion: definition.Version, AllowedActions: []string{"deploy"},
		MaximumRisk: RiskLevelProduction, Credentials: map[string]CredentialReference{"git": {Kind: "git-token", ID: "opaque"}}, Revision: 1,
	}
	if err := catalog.Bind(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	binding.Disabled = true
	binding.Revision = 2
	if err := catalog.Bind(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	actions, err := catalog.ListModelActions(context.Background(), binding.Scope, binding.DeploymentID)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 0 {
		t.Fatalf("disabled binding exposed actions: %#v", actions)
	}
	resolved, err := catalog.Resolve(context.Background(), binding.Scope, binding.DeploymentID, binding.SkillID, binding.SkillVersion, "deploy")
	if err == nil || resolved != nil {
		t.Fatalf("disabled binding resolved action: %#v, %v", resolved, err)
	}
}

func TestCatalogValidatesSchemaRestrictionsRiskAndCredentials(t *testing.T) {
	catalog := NewCatalog()
	definition := testSkillDefinition()
	if err := catalog.Register(context.Background(), definition); err != nil {
		t.Fatal(err)
	}
	scope := ScopeReference{Kind: "local", ID: "test"}
	missingCredential := &Binding{
		ID: "missing", Scope: scope, DeploymentID: "agent", SkillID: definition.ID,
		SkillVersion: definition.Version, AllowedActions: []string{"deploy"}, MaximumRisk: RiskLevelProduction, Revision: 1,
	}
	// A key not saved yet leaves the slot empty: the binding is stored and
	// its action reports the missing credential.
	if err := catalog.Bind(context.Background(), missingCredential); err != nil {
		t.Fatalf("binding awaiting its credential: %v", err)
	}
	awaiting, err := catalog.Resolve(context.Background(), scope, "agent", definition.ID, definition.Version, "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if requirement, missing := MissingActionCredential(awaiting); !missing || requirement.Name != "git" {
		t.Fatalf("MissingActionCredential = %#v, %v", requirement, missing)
	}
	wrongKind := cloneBinding(missingCredential)
	wrongKind.ID = "wrong-kind"
	wrongKind.Credentials = map[string]CredentialReference{"git": {Kind: "api_key", ID: "credential"}}
	if err := catalog.Bind(context.Background(), wrongKind); err == nil {
		t.Fatal("binding with a credential of the wrong kind unexpectedly succeeded")
	}
	disabled := cloneBinding(missingCredential)
	disabled.Disabled, disabled.Revision = true, 2
	if err := catalog.Bind(context.Background(), disabled); err != nil {
		t.Fatal(err)
	}
	tooRisky := cloneBinding(missingCredential)
	tooRisky.ID = "risky"
	tooRisky.MaximumRisk = RiskLevelWrite
	tooRisky.Credentials = map[string]CredentialReference{"git": {Kind: "git-token", ID: "credential"}}
	if err := catalog.Bind(context.Background(), tooRisky); err == nil {
		t.Fatal("binding above its maximum risk unexpectedly succeeded")
	}
	binding := cloneBinding(missingCredential)
	binding.ID = "valid"
	binding.Credentials = map[string]CredentialReference{"git": {Kind: "git-token", ID: "credential"}}
	binding.ArgumentRestrictions = map[string]map[string]ArgumentRule{
		"deploy": {"environment": {Const: "staging"}},
	}
	if err := catalog.Bind(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	bound, err := catalog.Resolve(context.Background(), scope, "agent", "release", "1.0.0", "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.ValidateInput(context.Background(), bound, map[string]interface{}{"environment": "staging", "revision": "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.ValidateInput(context.Background(), bound, map[string]interface{}{"environment": "production", "revision": "abc"}); err == nil {
		t.Fatal("binding restriction did not reject production")
	}
	if err := catalog.ValidateInput(context.Background(), bound, map[string]interface{}{"environment": "staging"}); err == nil {
		t.Fatal("schema did not reject a missing required field")
	}
	if _, err := catalog.Resolve(context.Background(), ScopeReference{Kind: "local", ID: "other"}, "agent", "release", "1.0.0", "deploy"); err == nil {
		t.Fatal("cross-scope action resolution unexpectedly succeeded")
	}
}

func TestCatalogRejectsInvalidJSONSchema(t *testing.T) {
	definition := testSkillDefinition()
	action := definition.Actions["deploy"]
	action.InputSchema = map[string]interface{}{"type": "not-a-json-schema-type"}
	definition.Actions["deploy"] = action
	if err := NewCatalog().Register(context.Background(), definition); err == nil {
		t.Fatal("invalid JSON Schema unexpectedly compiled")
	}
}

func TestCatalogRejectsExternalSchemaReferencesAndMutableVersions(t *testing.T) {
	definition := testSkillDefinition()
	action := definition.Actions["deploy"]
	action.InputSchema = map[string]interface{}{"$ref": "https://example.invalid/schema.json"}
	definition.Actions["deploy"] = action
	if err := NewCatalog().Register(context.Background(), definition); err == nil {
		t.Fatal("external JSON Schema reference unexpectedly compiled")
	}
	catalog := NewCatalog()
	definition = testSkillDefinition()
	if err := catalog.Register(context.Background(), definition); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Register(context.Background(), definition); err == nil {
		t.Fatal("immutable skill version was overwritten")
	}
}

func TestMaterializeTransportArgumentsKeepsCredentialsOutOfEnvelope(t *testing.T) {
	bound := &BoundAction{
		Definition: &Definition{Transport: TransportReference{
			Kind: "tool", Endpoint: "publish",
			Arguments: map[string]TransportArgument{
				"command":     {SourceArgument: "request"},
				"commandName": {Literal: "publisher"},
			},
		}},
		Action: Action{Name: "invoke"},
	}
	arguments, err := MaterializeTransportArguments(bound, map[string]interface{}{"request": "release 1.2.3", "credential": "must-not-pass"})
	if err != nil {
		t.Fatal(err)
	}
	if arguments["command"] != "release 1.2.3" || arguments["commandName"] != "publisher" || len(arguments) != 2 {
		t.Fatalf("transport projection = %#v", arguments)
	}
	if _, err := MaterializeTransportArguments(bound, map[string]interface{}{}); err == nil {
		t.Fatal("missing mapped input should fail")
	}
}

func TestBindingConfigurationMustBeDeclaredAndMatchSchema(t *testing.T) {
	ctx := context.Background()
	definition := testSkillDefinition()
	definition.BindingConfigSchema = map[string]interface{}{
		"type": "object", "additionalProperties": false, "required": []interface{}{"targetId"},
		"properties": map[string]interface{}{"targetId": map[string]interface{}{"type": "integer", "minimum": 1}},
	}
	catalog := NewCatalog()
	if err := catalog.Register(ctx, definition); err != nil {
		t.Fatal(err)
	}
	binding := &Binding{
		ID: "release", Scope: ScopeReference{Kind: "tenant", ID: "one"}, DeploymentID: "agent",
		SkillID: definition.ID, SkillVersion: definition.Version, AllowedActions: []string{"deploy"}, MaximumRisk: RiskLevelProduction,
		Credentials: map[string]CredentialReference{"git": {Kind: "git-token", ID: "opaque://git"}}, Config: map[string]interface{}{"targetId": 7}, Revision: 1,
	}
	if err := catalog.Bind(ctx, binding); err != nil {
		t.Fatal(err)
	}
	for name, config := range map[string]map[string]interface{}{
		"missing": {}, "zero": {"targetId": 0}, "fractional": {"targetId": 1.5}, "string": {"targetId": "7"}, "extra": {"targetId": 7, "other": true},
	} {
		invalid := *binding
		invalid.ID = "invalid-" + name
		invalid.Config = config
		if err := catalog.Bind(ctx, &invalid); err == nil {
			t.Fatalf("%s binding config unexpectedly validated: %#v", name, config)
		}
	}

	undeclared := testSkillDefinition()
	undeclared.Version = "1.0.1"
	if err := catalog.Register(ctx, undeclared); err != nil {
		t.Fatal(err)
	}
	invalid := *binding
	invalid.ID, invalid.SkillVersion = "undeclared", undeclared.Version
	if err := catalog.Bind(ctx, &invalid); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared binding config was accepted: %v", err)
	}
}

func TestDefinitionAllowsDistinctPerActionTransports(t *testing.T) {
	definition := &Definition{ID: "builtin", Version: "1", Name: "Builtin", Actions: map[string]Action{
		"fetch":    {Name: "fetch", Description: "Fetch URL", InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}, Risk: RiskLevelRead, SideEffect: SideEffectRead, Idempotency: IdempotencySupported, Transport: &TransportReference{Kind: "tool", Endpoint: "fetch-url"}},
		"download": {Name: "download", Description: "Download file", InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}, Risk: RiskLevelRead, SideEffect: SideEffectRead, Idempotency: IdempotencySupported, Transport: &TransportReference{Kind: "tool", Endpoint: "download-file"}},
	}}
	if err := validateDefinition(definition); err != nil {
		t.Fatal(err)
	}
	definition.Actions["download"] = Action{Name: "download", Description: "Download file", InputSchema: map[string]interface{}{"type": "object"}, Risk: RiskLevelRead, SideEffect: SideEffectRead, Idempotency: IdempotencySupported}
	if err := validateDefinition(definition); err == nil || !strings.Contains(err.Error(), "requires an action or definition transport") {
		t.Fatalf("error = %v", err)
	}
}

func TestDefinitionRequiresSafeIdempotentFinalizer(t *testing.T) {
	definition := &Definition{
		ID: "session", Version: "1.0.0", Name: "Session",
		Transport: TransportReference{Kind: "tool", Endpoint: "session"},
		Actions: map[string]Action{
			"start": {
				Name: "start", Description: "Acquire a session", Risk: RiskLevelRead, SideEffect: SideEffectRead,
				InputSchema:     map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
				FinalizerAction: "release", Idempotency: IdempotencySupported,
			},
			"release": {
				Name: "release", Description: "Release session use", Risk: RiskLevelRead, SideEffect: SideEffectNone,
				InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
				Idempotency: IdempotencySupported,
			},
		},
	}
	if err := validateDefinition(definition); err != nil {
		t.Fatal(err)
	}

	missing := cloneDefinition(definition)
	start := missing.Actions["start"]
	start.FinalizerAction = "missing"
	missing.Actions["start"] = start
	if err := validateDefinition(missing); err == nil || !strings.Contains(err.Error(), "missing finalizer") {
		t.Fatalf("missing finalizer error = %v", err)
	}

	sideEffecting := cloneDefinition(definition)
	release := sideEffecting.Actions["release"]
	release.SideEffect = SideEffectWrite
	sideEffecting.Actions["release"] = release
	if err := validateDefinition(sideEffecting); err == nil || !strings.Contains(err.Error(), "without external side effects") {
		t.Fatalf("side-effecting finalizer error = %v", err)
	}

	nonIdempotent := cloneDefinition(definition)
	release = nonIdempotent.Actions["release"]
	release.Idempotency = IdempotencyNone
	nonIdempotent.Actions["release"] = release
	if err := validateDefinition(nonIdempotent); err == nil || !strings.Contains(err.Error(), "must be idempotent") {
		t.Fatalf("non-idempotent finalizer error = %v", err)
	}
}

func TestDefinitionValidatesPortableHostingRequirements(t *testing.T) {
	definition := testSkillDefinition()
	definition.Requirements = Requirements{
		Storage: []StorageRequirement{{
			Name: "browser-profile", MountPath: "/var/lib/browser", Durability: StorageDurabilityPersistent,
			MinimumCapacity: "1Gi", Retention: StorageRetentionRetain, WritableGroup: testInt64Pointer(1001),
		}},
		Compute: &ComputeRequirements{
			Requests: ComputeResources{CPU: "100m", Memory: "256Mi"},
			Limits:   ComputeResources{CPU: "1000m", Memory: "1Gi"},
		},
	}
	if err := validateDefinition(definition); err != nil {
		t.Fatal(err)
	}
	catalog := NewCatalog()
	if err := catalog.Register(t.Context(), definition); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.GetDefinition(t.Context(), definition.ID, definition.Version)
	if err != nil || len(loaded.Requirements.Storage) != 1 || loaded.Requirements.Storage[0].Retention != StorageRetentionRetain {
		t.Fatalf("portable hosting requirements were not preserved: %#v, %v", loaded.Requirements, err)
	}
}

func TestDefinitionRejectsUnsafeHostingRequirements(t *testing.T) {
	for name, requirements := range map[string]Requirements{
		"relative mount": {Storage: []StorageRequirement{{Name: "workspace", MountPath: "workspace", Durability: StorageDurabilityEphemeral}}},
		"duplicate mount": {Storage: []StorageRequirement{
			{Name: "one", MountPath: "/workspace", Durability: StorageDurabilityEphemeral},
			{Name: "two", MountPath: "/workspace", Durability: StorageDurabilityEphemeral},
		}},
		"persistent without capacity":  {Storage: []StorageRequirement{{Name: "workspace", MountPath: "/workspace", Durability: StorageDurabilityPersistent, Retention: StorageRetentionRetain}}},
		"persistent without retention": {Storage: []StorageRequirement{{Name: "workspace", MountPath: "/workspace", Durability: StorageDurabilityPersistent, MinimumCapacity: "1Gi"}}},
		"retained ephemeral":           {Storage: []StorageRequirement{{Name: "workspace", MountPath: "/workspace", Durability: StorageDurabilityEphemeral, Retention: StorageRetentionRetain}}},
		"invalid writable group":       {Storage: []StorageRequirement{{Name: "workspace", MountPath: "/workspace", Durability: StorageDurabilityEphemeral, WritableGroup: testInt64Pointer(0)}}},
		"invalid compute":              {Compute: &ComputeRequirements{Limits: ComputeResources{Memory: "one-gigabyte"}}},
		"unknown tenancy":              {Tenancy: "global"},
		"shared with storage":          {Tenancy: TenancyShared, Storage: []StorageRequirement{{Name: "workspace", MountPath: "/workspace", Durability: StorageDurabilityEphemeral}}},
		"shared with environment":      {Tenancy: TenancyShared, Environment: []string{"API_TOKEN"}},
		"shared with configuration":    {Tenancy: TenancyShared, Configuration: []string{"workspace.url"}},
	} {
		t.Run(name, func(t *testing.T) {
			definition := testSkillDefinition()
			definition.Requirements = requirements
			if err := validateDefinition(definition); err == nil || !strings.Contains(err.Error(), "hosting requirements") {
				t.Fatalf("unsafe hosting requirements were accepted: %#v, %v", requirements, err)
			}
		})
	}
}

func TestDefinitionAcceptsTenancy(t *testing.T) {
	for _, tenancy := range []Tenancy{"", TenancyTenant, TenancyShared} {
		definition := testSkillDefinition()
		definition.Requirements = Requirements{Tenancy: tenancy, Compute: &ComputeRequirements{Requests: ComputeResources{CPU: "100m"}}}
		if err := validateDefinition(definition); err != nil {
			t.Fatalf("tenancy %q rejected: %v", tenancy, err)
		}
	}
	definition := testSkillDefinition()
	definition.Requirements = Requirements{Tenancy: TenancyShared}
	catalog := NewCatalog()
	if err := catalog.Register(t.Context(), definition); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.GetDefinition(t.Context(), definition.ID, definition.Version)
	if err != nil || loaded.Requirements.Tenancy != TenancyShared {
		t.Fatalf("shared tenancy was not preserved: %#v, %v", loaded.Requirements, err)
	}
}

func testInt64Pointer(value int64) *int64 { return &value }

func TestModelActionsHideKernelResolvedArgumentsWhileExecutionSchemaStaysStrict(t *testing.T) {
	ctx := context.Background()
	catalog := NewCatalog()
	definition := &Definition{
		ID: "portfolio", Version: "1", Name: "Portfolio", Transport: TransportReference{Kind: "kernel", Endpoint: "kernel://portfolio"},
		Actions: map[string]Action{"pause": {
			Name: "pause", Description: "Pause a resource", Risk: RiskLevelWrite, SideEffect: SideEffectWrite, Idempotency: IdempotencyRequired,
			InputSchema: map[string]interface{}{
				"type": "object", "additionalProperties": false,
				"properties": map[string]interface{}{
					"resourceId":       map[string]interface{}{"type": "string"},
					"expectedRevision": map[string]interface{}{"type": "integer", "minimum": 1, SchemaExtensionKernelResolved: true, SchemaExtensionKernelSource: "revision"},
				},
				"required": []interface{}{"resourceId", "expectedRevision"},
			},
		}},
	}
	if err := catalog.Register(ctx, definition); err != nil {
		t.Fatal(err)
	}
	scope := ScopeReference{Kind: "tenant", ID: "one"}
	if err := catalog.Bind(ctx, &Binding{ID: "portfolio", Revision: 1, Scope: scope, DeploymentID: "agent", SkillID: definition.ID, SkillVersion: definition.Version, AllowedActions: []string{"pause"}, MaximumRisk: RiskLevelWrite}); err != nil {
		t.Fatal(err)
	}
	actions, err := catalog.ListModelActions(ctx, scope, "agent")
	if err != nil || len(actions) != 1 {
		t.Fatalf("model actions = %#v, %v", actions, err)
	}
	properties, _ := actions[0].InputSchema["properties"].(map[string]interface{})
	if _, visible := properties["expectedRevision"]; visible {
		t.Fatalf("kernel concurrency token leaked into model schema: %#v", actions[0].InputSchema)
	}
	if strings.Contains(fmt.Sprint(actions[0].InputSchema), SchemaExtensionKernelSource) {
		t.Fatalf("kernel source leaked into model schema: %#v", actions[0].InputSchema)
	}
	if required, _ := actions[0].InputSchema["required"].([]interface{}); len(required) != 1 || required[0] != "resourceId" {
		t.Fatalf("model required fields = %#v", required)
	}
	bound, err := catalog.Resolve(ctx, scope, "agent", definition.ID, definition.Version, "pause")
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.ValidateInput(ctx, bound, map[string]interface{}{"resourceId": "resource-1"}); err == nil {
		t.Fatal("canonical execution schema accepted unresolved concurrency token")
	}
}

func TestModelActionsHideBindingResolvedArgumentsWhileExecutionSchemaStaysStrict(t *testing.T) {
	ctx := context.Background()
	catalog := NewCatalog()
	definition := &Definition{
		ID: "customer-records", Version: "1", Name: "Customer records",
		Actions: map[string]Action{"lookup": {
			Name: "lookup", Description: "Look up records", Risk: RiskLevelRead, SideEffect: SideEffectRead,
			Idempotency: IdempotencySupported, ExternalOperationPolicy: ExternalOperationForbidden,
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query":  map[string]interface{}{"type": "string"},
					"userId": map[string]interface{}{"type": "string"},
				},
				"required": []interface{}{"query", "userId"}, "additionalProperties": false,
			},
			OutputSchema: map[string]interface{}{"type": "object"},
		}},
		Transport: TransportReference{Kind: "tool", Endpoint: "customer-records"},
	}
	if err := catalog.Register(ctx, definition); err != nil {
		t.Fatal(err)
	}
	binding := &Binding{
		ID: "customer", Scope: ScopeReference{Kind: "tenant", ID: "1"}, DeploymentID: "support-agent",
		SkillID: definition.ID, SkillVersion: definition.Version, AllowedActions: []string{"lookup"}, MaximumRisk: RiskLevelRead, Revision: 1,
		ArgumentBindings: map[string]map[string]BindingArgumentValue{"lookup": {
			"userId": {Source: BindingArgumentVerifiedClaim, Claim: "userId"},
		}},
	}
	if err := catalog.Bind(ctx, binding); err != nil {
		t.Fatal(err)
	}
	actions, err := catalog.ListModelActions(ctx, binding.Scope, binding.DeploymentID)
	if err != nil || len(actions) != 1 {
		t.Fatalf("actions = %#v, %v", actions, err)
	}
	properties, _ := actions[0].InputSchema["properties"].(map[string]interface{})
	if _, visible := properties["userId"]; visible {
		t.Fatalf("binding-resolved userId leaked into model schema: %#v", actions[0].InputSchema)
	}
	required, _ := actions[0].InputSchema["required"].([]interface{})
	if len(required) != 1 || required[0] != "query" {
		t.Fatalf("model required inputs = %#v", required)
	}
	bound, err := catalog.Resolve(ctx, binding.Scope, binding.DeploymentID, definition.ID, definition.Version, "lookup")
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.ValidateInput(ctx, bound, map[string]interface{}{"query": "open orders"}); err == nil {
		t.Fatal("execution schema must still require the bound userId")
	}
}

func testSkillDefinition() *Definition {
	return &Definition{
		ID: "release", Version: "1.0.0", Name: "Release", Description: "Release software",
		Transport: TransportReference{Kind: "local", Endpoint: "internal://release"},
		Actions: map[string]Action{
			"deploy": {
				Name: "deploy", Description: "Deploy a revision", SideEffect: SideEffectExternal,
				Risk: RiskLevelProduction, Idempotency: IdempotencyRequired,
				Credentials:       []CredentialRequirement{{Name: "git", Kind: "git-token"}},
				SemanticArguments: map[string]string{"target": "environment", "artifact": "revision"},
				InputSchema: map[string]interface{}{
					"type": "object", "additionalProperties": false,
					"properties": map[string]interface{}{
						"environment": map[string]interface{}{"type": "string"},
						"revision":    map[string]interface{}{"type": "string", "minLength": 1},
					},
					"required": []interface{}{"environment", "revision"},
				},
			},
		},
	}
}
