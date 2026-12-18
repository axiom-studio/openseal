package llm

import (
	"slices"
	"strings"

	opensealmodels "github.com/axiom-studio/openseal/pkg/models"
)

// Surfaced tools (model-step v2). A load_capabilities result can make tools
// callable partway through the path: each such tool carries Surface = the id
// of that tool entry, and the entry lists the names in Surfaces. Tools with
// Surface "" (harness, core and loaded tools carried over a compaction) are
// callable from the first entry. The request is neutral; each adapter decides
// how a surfaced tool reaches the model:
//
//   - Anthropic declares surfaced tools with defer_loading and references
//     them from the surfacing tool_result (tool_reference blocks). Deferred
//     tools are not part of the cached prefix, so a load keeps it.
//   - Responses with tool additions declares them with an additional_tools
//     input item right after the surfacing output, which also keeps it.
//   - Chat on the Axiom gateway declares them with defer_loading and
//     references them from the surfacing tool message (tool_reference
//     parts). The gateway renders that natively where the provider can load
//     tools mid-conversation, so a load keeps the prefix there too.
//   - Chat elsewhere, and Responses without tool additions, append them to
//     the tool list (grow-only): the provider renders tools before the
//     instructions and messages, so a load breaks the cached prefix after
//     the tools.

// stepStartTools returns the tools callable from the first entry, in order.
func stepStartTools(tools []opensealmodels.ModelStepTool) []opensealmodels.ModelStepTool {
	out := make([]opensealmodels.ModelStepTool, 0, len(tools))
	for _, tool := range tools {
		if tool.Surface == "" {
			out = append(out, tool)
		}
	}
	return out
}

// surfacedBy maps each surfacing entry id to the tools it surfaced, in
// request order (the kernel orders them as the entry lists them).
func surfacedBy(tools []opensealmodels.ModelStepTool) map[string][]opensealmodels.ModelStepTool {
	var out map[string][]opensealmodels.ModelStepTool
	for _, tool := range tools {
		if tool.Surface == "" {
			continue
		}
		if out == nil {
			out = map[string][]opensealmodels.ModelStepTool{}
		}
		out[tool.Surface] = append(out[tool.Surface], tool)
	}
	return out
}

// stepSurfaceGuidance returns, per surfacing entry id, the live-browser
// guidance its surfaced tools add: the guidance parts not already in the
// system prompt (start tools) or in an earlier surfacing entry's result. It
// depends only on the request, so each entry renders the same text on every
// step and the cached prefix holds.
func stepSurfaceGuidance(tools []opensealmodels.ModelStepTool, entries []opensealmodels.SessionEntryView) map[string]string {
	surfaced := surfacedBy(tools)
	if len(surfaced) == 0 {
		return nil
	}
	canAsk := stepCanAskUser(tools)
	offered := stepStartTools(tools)
	given := stepBrowserGuidanceParts(offered, canAsk)
	var out map[string]string
	for i := range entries {
		added := surfaced[entries[i].ID]
		if len(added) == 0 {
			continue
		}
		offered = append(offered, added...)
		var fresh []string
		for _, part := range stepBrowserGuidanceParts(offered, canAsk) {
			if !slices.Contains(given, part) {
				fresh = append(fresh, part)
				given = append(given, part)
			}
		}
		if len(fresh) == 0 {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[entries[i].ID] = "Live browser: " + strings.Join(fresh, " ")
	}
	return out
}

// stepToolEntryText is a tool entry's result text as every adapter sends it:
// the result's non-image parts, then the live-browser guidance its surfaced
// tools add, if any.
func stepToolEntryText(c providerCall, entry *opensealmodels.SessionEntryView) string {
	text := stepToolResultText(entry.Tool.Result.Content, c.omitImages)
	if guidance := c.surfaceGuidance[entry.ID]; guidance != "" {
		if text == "" {
			return guidance
		}
		return text + "\n\n" + guidance
	}
	return text
}
