package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
)

func TestDefinitionValidatesCommands(t *testing.T) {
	valid := Command{Name: "follow-up", Description: "Follow up with a recruiter", Prompt: "Write to {recruiter} at {company}.", Blanks: []string{"recruiter", "company"}}
	tooMany := make([]Command, MaxAgentCommands+1)
	for index := range tooMany {
		tooMany[index] = Command{Name: fmt.Sprintf("c%d", index), Description: "d", Prompt: "p"}
	}
	for name, testCase := range map[string]struct {
		commands []Command
		wantErr  string
	}{
		"valid":                {commands: []Command{valid, {Name: "digest", Description: "Daily digest", Prompt: "Summarize today."}}},
		"blank with a space":   {commands: []Command{{Name: "ask", Description: "d", Prompt: "Ask {blank name}.", Blanks: []string{"blank name"}}}},
		"leading slash":        {commands: []Command{{Name: "/follow-up", Description: "d", Prompt: "p"}}, wantErr: "name"},
		"upper case name":      {commands: []Command{{Name: "Follow", Description: "d", Prompt: "p"}}, wantErr: "name"},
		"name too long":        {commands: []Command{{Name: strings.Repeat("a", 41), Description: "d", Prompt: "p"}}, wantErr: "name"},
		"duplicate name":       {commands: []Command{valid, valid}, wantErr: "twice"},
		"too many":             {commands: tooMany, wantErr: "at most"},
		"empty description":    {commands: []Command{{Name: "a", Description: " ", Prompt: "p"}}, wantErr: "description"},
		"two-line description": {commands: []Command{{Name: "a", Description: "one\ntwo", Prompt: "p"}}, wantErr: "description"},
		"long description":     {commands: []Command{{Name: "a", Description: strings.Repeat("d", 121), Prompt: "p"}}, wantErr: "description"},
		"empty prompt":         {commands: []Command{{Name: "a", Description: "d"}}, wantErr: "prompt"},
		"long prompt":          {commands: []Command{{Name: "a", Description: "d", Prompt: strings.Repeat("p", 4001)}}, wantErr: "prompt"},
		"undeclared blank":     {commands: []Command{{Name: "a", Description: "d", Prompt: "Write to {someone}."}}, wantErr: "not a declared blank"},
		"unused blank":         {commands: []Command{{Name: "a", Description: "d", Prompt: "Write.", Blanks: []string{"someone"}}}, wantErr: "does not appear"},
		"duplicate blank":      {commands: []Command{{Name: "a", Description: "d", Prompt: "{x}", Blanks: []string{"x", "x"}}}, wantErr: "twice"},
		"long blank":           {commands: []Command{{Name: "a", Description: "d", Prompt: "{" + strings.Repeat("b", 41) + "}", Blanks: []string{strings.Repeat("b", 41)}}}, wantErr: "blank"},
	} {
		t.Run(name, func(t *testing.T) {
			definition := testDefinition("1.0.0", capability.RiskLevelWrite, 1)
			definition.Commands = testCase.commands
			err := definition.Validate()
			if testCase.wantErr == "" {
				if err != nil {
					t.Fatalf("valid commands rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("error = %v, want it to mention %q", err, testCase.wantErr)
			}
		})
	}
}

// Commands are behavior, so they travel with an exported Agent.
func TestManifestRoundTripKeepsCommands(t *testing.T) {
	definition := testDefinition("1.0.0", capability.RiskLevelWrite, 1)
	definition.Commands = []Command{{Name: "digest", Description: "Daily digest", Prompt: "Summarize {day}.", Blanks: []string{"day"}}}
	manifest, err := ExportManifest(ManifestExportRequest{Definition: definition, Metadata: ManifestMetadata{ID: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := CompileManifest(manifest, "operator", DefinitionProvenance{})
	if err != nil {
		t.Fatal(err)
	}
	if len(compiled.Commands) != 1 || compiled.Commands[0].Prompt != "Summarize {day}." {
		t.Fatalf("compiled commands = %#v", compiled.Commands)
	}
}
