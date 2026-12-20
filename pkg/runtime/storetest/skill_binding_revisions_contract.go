package storetest

import (
	"context"
	"testing"

	"github.com/axiom-studio/openseal/pkg/skill"
)

// The binding revision listing contract both SQL stores run.

// SkillBindingRevisionStore is a skill catalog store under test that lists
// binding revisions.
type SkillBindingRevisionStore interface {
	skill.CatalogStore
	skill.CatalogBindingRevisionStore
}

// RunSkillBindingRevisionsContract checks that a revision listing carries
// each row's disabled flag and the definition variants its reference
// matches, read live: activation reuses a snapshot on this listing alone.
func RunSkillBindingRevisionsContract(t *testing.T, store SkillBindingRevisionStore) {
	t.Helper()
	ctx := context.Background()
	scope := skill.ScopeReference{Kind: "tenant", ID: "revisions"}
	writer := skill.NewCatalogWithStore(store)
	if err := writer.Register(ctx, SkillIdentityProbeDefinition("research", "1.0.0", "")); err != nil {
		t.Fatal(err)
	}
	for _, binding := range []*skill.Binding{
		{ID: "unqualified", SkillID: "research", SkillVersion: "1.0.0"},
		{ID: "qualified", SkillID: "research", SkillVersion: "1.0.0", SourceIdentity: "catalog::@zoe/research"},
		{ID: "disabled", SkillID: "research", SkillVersion: "1.0.0", Disabled: true},
	} {
		binding.Scope, binding.DeploymentID, binding.Revision = scope, "agent", 1
		binding.EnablePrompt, binding.MaximumRisk = true, skill.RiskLevelRead
		if err := store.SaveSkillBinding(ctx, binding, 0); err != nil {
			t.Fatal(err)
		}
	}
	list := func() map[string]skill.BindingRevision {
		t.Helper()
		revisions, err := store.ListSkillBindingRevisions(ctx, scope, "agent")
		if err != nil {
			t.Fatal(err)
		}
		byID := make(map[string]skill.BindingRevision, len(revisions))
		for _, revision := range revisions {
			byID[revision.ID] = revision
		}
		return byID
	}
	got := list()
	if len(got) != 3 || got["unqualified"].DefinitionVariants != 1 || got["unqualified"].DefinitionIdentity != "" || got["unqualified"].Disabled {
		t.Fatalf("unqualified revision = %#v", got["unqualified"])
	}
	if got["qualified"].DefinitionVariants != 0 || !got["disabled"].Disabled || got["disabled"].DefinitionVariants != 0 {
		t.Fatalf("revisions = %#v", got)
	}
	if err := writer.Register(ctx, SkillIdentityProbeDefinition("research", "1.0.0", "catalog::@zoe/research")); err != nil {
		t.Fatal(err)
	}
	got = list()
	if got["unqualified"].DefinitionVariants != 2 {
		t.Fatalf("a new source variant must reach the unqualified reference: %#v", got["unqualified"])
	}
	if got["qualified"].DefinitionVariants != 1 || got["qualified"].DefinitionIdentity != "catalog::@zoe/research" {
		t.Fatalf("qualified revision = %#v", got["qualified"])
	}
}
