package llm_test

import (
	"testing"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/llm/internal/steptest"
	"github.com/axiom-studio/openseal/pkg/models"
)

// A load only adds surfaced tools, so the digest Anthropic reasoning replay
// compares (ReasoningCutoff (b)) does not change.
func TestToolsDigestIgnoresSurfaced(t *testing.T) {
	before := []models.ModelStepTool{steptest.Tools[0], steptest.Tools[1]}
	surfaced := steptest.Tools[2]
	surfaced.Surface = "t1"
	after := append(append([]models.ModelStepTool(nil), before...), surfaced)
	if llm.ToolsDigest(before) != llm.ToolsDigest(after) {
		t.Fatal("a surfaced tool changed the tools digest")
	}
	// A carried loaded tool is callable from the start and counts.
	if llm.ToolsDigest(before) == llm.ToolsDigest(steptest.Tools) {
		t.Fatal("a carried tool did not change the tools digest")
	}
}
