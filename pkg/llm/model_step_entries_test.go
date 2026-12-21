package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

var entriesTestNow = time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)

// stepReplayRules are the replay rules each provider API's adapter reports.
var stepReplayRules = map[models.ModelStepProvider]ReplayRules{
	models.ModelStepProviderAnthropic: {GatewayDropsAll: true, SignsPrefix: true},
	models.ModelStepProviderResponses: {GatewayTTL: 23 * time.Hour, GatewayEncryptedCap: 128, DropsOlderReasoning: true},
	models.ModelStepProviderChat:      {CurrentExchangeOnly: true},
}

// replayProvider is a StepProvider that only names its API and replay rules.
type replayProvider struct{ api models.ModelStepProvider }

func (p replayProvider) API() models.ModelStepProvider                  { return p.api }
func (p replayProvider) Replay() ReplayRules                            { return stepReplayRules[p.api] }
func (replayProvider) OutputCap(Call) (int64, OutputLimitSource, error) { return 0, "", nil }
func (replayProvider) Render(Call) (any, int, int, error)               { return nil, 0, 0, nil }
func (replayProvider) Call(context.Context, Call) (*Outcome, error)     { return nil, nil }

func entriesTestBinding(provider models.ModelStepProvider) StepBinding {
	return StepBinding{provider: provider, replay: stepReplayRules[provider], model: "model-a", systemDigest: "sha256:sys", toolsDigest: "sha256:tools"}
}

func userView(seq int64) models.SessionEntryView {
	return models.SessionEntryView{
		ID: fmt.Sprintf("u%d", seq), Sequence: seq, Type: models.SessionEntryUser, CreatedAt: entriesTestNow,
		User: &models.UserEntryView{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "hi"}}},
	}
}

func assistantView(seq int64, binding StepBinding, mutate func(*models.AssistantEntry)) models.SessionEntryView {
	assistant := &models.AssistantEntry{
		Provider: binding.provider, Model: binding.model,
		SystemDigest: binding.systemDigest, ToolsDigest: binding.toolsDigest,
		Text: "ok", StopReason: models.ModelStopEnd,
	}
	if mutate != nil {
		mutate(assistant)
	}
	return models.SessionEntryView{ID: fmt.Sprintf("a%d", seq), Sequence: seq, Type: models.SessionEntryAssistant, CreatedAt: entriesTestNow, Assistant: assistant}
}

func TestReasoningCutoffModelChange(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderAnthropic)
	entries := []models.SessionEntryView{
		userView(1),
		assistantView(2, current, func(a *models.AssistantEntry) { a.Model = "model-b" }),
		assistantView(3, current, func(a *models.AssistantEntry) { a.Provider = models.ModelStepProviderResponses }),
		assistantView(4, current, func(a *models.AssistantEntry) { a.Model = "MODEL-A" }),
	}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 3 {
		t.Fatalf("cutoff = %d, want 3", got)
	}
	if got := ReasoningCutoff(entries[:1], current, entriesTestNow, false); got != 0 {
		t.Fatalf("cutoff without assistants = %d, want 0", got)
	}
}

func TestReasoningCutoffModelChangeEntry(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderAnthropic)
	entries := []models.SessionEntryView{
		userView(1),
		assistantView(2, current, nil),
		{ID: "m3", Sequence: 3, Type: models.SessionEntryModelChange, CreatedAt: entriesTestNow, ModelChange: &models.ModelChangeEntry{Provider: "anthropic", Model: "model-a"}},
		assistantView(4, current, nil),
	}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 3 {
		t.Fatalf("cutoff = %d, want 3", got)
	}
}

func TestReasoningCutoffAnthropicToolsDigestChange(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderAnthropic)
	entries := []models.SessionEntryView{
		userView(1),
		assistantView(2, current, func(a *models.AssistantEntry) { a.ToolsDigest = "sha256:old" }),
		assistantView(3, current, nil),
	}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 2 {
		t.Fatalf("anthropic cutoff = %d, want 2", got)
	}
	// Only Anthropic signatures bind the tool set.
	for _, provider := range []models.ModelStepProvider{models.ModelStepProviderResponses, models.ModelStepProviderChat} {
		other := entriesTestBinding(provider)
		list := []models.SessionEntryView{
			userView(1),
			assistantView(2, other, func(a *models.AssistantEntry) { a.ToolsDigest = "sha256:old" }),
		}
		if got := ReasoningCutoff(list, other, entriesTestNow, false); got != 0 {
			t.Fatalf("%s cutoff = %d, want 0", provider, got)
		}
	}
}

func TestReasoningCutoffSystemDigestChange(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderAnthropic)
	entries := []models.SessionEntryView{
		userView(1),
		assistantView(2, current, nil),
		assistantView(3, current, func(a *models.AssistantEntry) { a.SystemDigest = "sha256:old" }),
		assistantView(4, current, nil),
	}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 3 {
		t.Fatalf("cutoff = %d, want 3", got)
	}
}

func TestReasoningCutoffKeptTailBeforeCompaction(t *testing.T) {
	for _, provider := range []models.ModelStepProvider{models.ModelStepProviderAnthropic, models.ModelStepProviderResponses, models.ModelStepProviderChat} {
		current := entriesTestBinding(provider)
		entries := []models.SessionEntryView{
			{ID: "c10", Sequence: 10, Type: models.SessionEntryCompaction, CreatedAt: entriesTestNow, Compaction: &models.CompactionEntryView{Summary: "summary", FirstKeptEntryID: "u6"}},
			userView(6),
			assistantView(7, current, nil),
			assistantView(8, current, nil),
			assistantView(11, current, nil),
		}
		if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 8 {
			t.Fatalf("%s cutoff = %d, want 8", provider, got)
		}
	}
}

func responsesNative(encrypted int) *models.AssistantNative {
	native := &models.AssistantNative{}
	for i := 0; i < encrypted; i++ {
		native.Responses = append(native.Responses, json.RawMessage(fmt.Sprintf(`{"type":"reasoning","id":"rs_%d","encrypted_content":"enc"}`, i)))
	}
	native.Responses = append(native.Responses,
		json.RawMessage(`{"type":"reasoning","id":"rs_plain","summary":[]}`),
		json.RawMessage(`{"type":"message","id":"msg","content":[]}`))
	return native
}

func TestReasoningCutoffGatewayTTL23h(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderResponses)
	current.gateway = true
	old := assistantView(2, current, nil)
	old.CreatedAt = entriesTestNow.Add(-23*time.Hour - time.Minute)
	edge := assistantView(3, current, nil)
	edge.CreatedAt = entriesTestNow.Add(-23 * time.Hour)
	entries := []models.SessionEntryView{userView(1), old, edge, assistantView(4, current, nil)}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 2 {
		t.Fatalf("gateway cutoff = %d, want 2", got)
	}
	current.gateway = false
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 0 {
		t.Fatalf("direct cutoff = %d, want 0", got)
	}
}

func TestReasoningCutoffGatewayCap128(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderResponses)
	current.gateway = true
	withItems := func(seq int64, n int) models.SessionEntryView {
		return assistantView(seq, current, func(a *models.AssistantEntry) { a.Native = responsesNative(n) })
	}
	// 135 items: 7 over the cap rounds up to one block of 64, which is
	// dropped by the entry at 4 (5 + 10 + 60), keeping 60.
	entries := []models.SessionEntryView{userView(1), withItems(2, 5), withItems(3, 10), withItems(4, 60), withItems(5, 60)}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 4 {
		t.Fatalf("cutoff = %d, want 4", got)
	}
	// Reasoning already dropped by another rule does not count: after a
	// model change at 3 only 60 + 60 remain.
	entries = []models.SessionEntryView{userView(1), withItems(2, 100), stepModelChangeView("m3", 3), withItems(4, 60), withItems(5, 60)}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 3 {
		t.Fatalf("cutoff after model change = %d, want 3", got)
	}
	// Exactly 128 fits.
	entries = []models.SessionEntryView{userView(1), withItems(2, 64), withItems(3, 64)}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 0 {
		t.Fatalf("cutoff at cap = %d, want 0", got)
	}
	current.gateway = false
	entries = []models.SessionEntryView{userView(1), withItems(2, 100), withItems(3, 100)}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 0 {
		t.Fatalf("direct cutoff = %d, want 0", got)
	}
}

// Past the cap the cutoff moves in whole blocks, not on every step: a lane
// that adds 4 reasoning items per step keeps the same cutoff for 16 steps at
// a time, so the replayed input stays a cached prefix in between.
func TestReasoningCutoffGatewayCapMovesInBlocks(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderResponses)
	current.gateway = true
	entries := []models.SessionEntryView{userView(1)}
	var cutoffs []int64
	for seq := int64(2); seq < 2+80; seq++ {
		entries = append(entries, assistantView(seq, current, func(a *models.AssistantEntry) { a.Native = responsesNative(4) }))
		cutoff := ReasoningCutoff(entries, current, entriesTestNow, false)
		kept := 0
		for _, entry := range entries {
			if entry.Assistant != nil && entry.Sequence > cutoff {
				kept += encryptedReasoningItems(entry.Assistant.Native)
			}
		}
		if kept > current.replay.GatewayEncryptedCap {
			t.Fatalf("step %d keeps %d items", seq, kept)
		}
		if n := len(cutoffs); n == 0 || cutoffs[n-1] != cutoff {
			cutoffs = append(cutoffs, cutoff)
		}
	}
	// 80 steps × 4 = 320 items: the cutoff is 0 up to 128 items, then
	// moves at 132, 196 and 260 items.
	if want := []int64{0, 17, 33, 49}; !slices.Equal(cutoffs, want) {
		t.Fatalf("cutoffs = %v, want %v", cutoffs, want)
	}
}

// With ReasoningSteps N only the newest 1 to N steps replay their
// reasoning, the cutoff moving N steps at a time; an API that needs every
// step's reasoning (Chat, for Gemini's thought signatures) keeps it all.
func TestReasoningCutoffKeepsTheNewestSteps(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderResponses).WithReasoningSteps(3)
	entries := []models.SessionEntryView{userView(1)}
	var cutoffs []int64
	for seq := int64(2); seq < 2+10; seq++ {
		entries = append(entries, assistantView(seq, current, func(a *models.AssistantEntry) { a.Native = responsesNative(1) }))
		cutoff := ReasoningCutoff(entries, current, entriesTestNow, false)
		kept := 0
		for _, entry := range entries {
			if entry.Assistant != nil && entry.Sequence > cutoff {
				kept++
			}
		}
		if kept < 1 || kept > 3 || cutoff >= seq {
			t.Fatalf("%d steps: cutoff %d keeps %d", seq-1, cutoff, kept)
		}
		cutoffs = append(cutoffs, cutoff)
	}
	// Steps 1-2 keep all; from 3 steps on reasoning starts at step 3, 6, 9.
	if want := []int64{0, 0, 3, 3, 3, 6, 6, 6, 9, 9}; !slices.Equal(cutoffs, want) {
		t.Fatalf("cutoffs = %v, want %v", cutoffs, want)
	}
	chat := entriesTestBinding(models.ModelStepProviderChat).WithReasoningSteps(3)
	for i := 1; i < len(entries); i++ {
		entries[i].Assistant.Provider = models.ModelStepProviderChat
	}
	if got := ReasoningCutoff(entries[1:], chat, entriesTestNow, false); got != 0 {
		t.Fatalf("chat cutoff = %d, want 0", got)
	}
}

func TestReasoningCutoffChatBeforeLastUser(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderChat)
	entries := []models.SessionEntryView{
		userView(1),
		assistantView(2, current, nil),
		assistantView(3, current, nil),
		userView(4),
		assistantView(5, current, nil),
	}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 3 {
		t.Fatalf("chat cutoff = %d, want 3", got)
	}
	responses := entriesTestBinding(models.ModelStepProviderResponses)
	for i := range entries {
		if entries[i].Assistant != nil {
			entries[i].Assistant.Provider = responses.provider
		}
	}
	if got := ReasoningCutoff(entries, responses, entriesTestNow, false); got != 0 {
		t.Fatalf("responses cutoff = %d, want 0", got)
	}
}

func TestReasoningCutoffGatewayAnthropicDropsAll(t *testing.T) {
	current := entriesTestBinding(models.ModelStepProviderAnthropic)
	current.gateway = true
	entries := []models.SessionEntryView{userView(1), assistantView(2, current, nil), userView(3)}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 3 {
		t.Fatalf("gateway anthropic cutoff = %d, want 3", got)
	}
	current.gateway = false
	if got := ReasoningCutoff(entries, current, entriesTestNow, true); got != 3 {
		t.Fatalf("dropAll cutoff = %d, want 3", got)
	}
	if got := ReasoningCutoff(entries, current, entriesTestNow, false); got != 0 {
		t.Fatalf("direct cutoff = %d, want 0", got)
	}
}

// TestReasoningCutoffIsLeadingRun checks, over many generated paths, that no
// replayed reasoning precedes dropped reasoning and that every forcing entry
// is dropped.
func TestReasoningCutoffIsLeadingRun(t *testing.T) {
	providers := []models.ModelStepProvider{models.ModelStepProviderAnthropic, models.ModelStepProviderResponses, models.ModelStepProviderChat}
	seed := uint64(7)
	next := func(n int) int {
		seed = seed*6364136223846793005 + 1442695040888963407
		return int((seed >> 33) % uint64(n))
	}
	for iteration := 0; iteration < 500; iteration++ {
		current := entriesTestBinding(providers[next(3)])
		current.gateway = next(2) == 0 && current.provider != models.ModelStepProviderAnthropic
		var entries []models.SessionEntryView
		entries = append(entries, userView(1))
		seq := int64(1)
		for i := 0; i < 12; i++ {
			seq++
			switch next(6) {
			case 0:
				entries = append(entries, userView(seq))
			case 1:
				if next(4) == 0 {
					entries = append(entries, models.SessionEntryView{ID: fmt.Sprintf("m%d", seq), Sequence: seq, Type: models.SessionEntryModelChange, CreatedAt: entriesTestNow, ModelChange: &models.ModelChangeEntry{Provider: string(current.provider), Model: current.model}})
					continue
				}
				fallthrough
			default:
				entry := assistantView(seq, current, func(a *models.AssistantEntry) {
					switch next(5) {
					case 0:
						a.Model = "other"
					case 1:
						a.ToolsDigest = "sha256:old"
					case 2:
						a.Native = responsesNative(next(80))
					}
				})
				if next(5) == 0 {
					entry.CreatedAt = entriesTestNow.Add(-30 * time.Hour)
				}
				entries = append(entries, entry)
			}
		}
		cutoff := ReasoningCutoff(entries, current, entriesTestNow, false)
		seenReplayed := false
		for i := range entries {
			if entries[i].Type != models.SessionEntryAssistant {
				continue
			}
			replayed := ReplaysReasoning(&entries[i], current.provider, cutoff)
			if replayed {
				seenReplayed = true
			} else if seenReplayed && entries[i].Sequence <= cutoff {
				t.Fatalf("iteration %d: entry %d dropped after a replayed entry (cutoff %d)", iteration, entries[i].Sequence, cutoff)
			}
			if entries[i].Assistant.Model == "other" && replayed {
				t.Fatalf("iteration %d: changed-model entry %d replayed (cutoff %d)", iteration, entries[i].Sequence, cutoff)
			}
		}
	}
}

func TestStepToolsDigestStableAcrossMapOrder(t *testing.T) {
	build := func(reverse bool) []models.ModelStepTool {
		properties := map[string]interface{}{}
		keys := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta"}
		if reverse {
			for i := len(keys) - 1; i >= 0; i-- {
				properties[keys[i]] = map[string]interface{}{"type": "string", "description": keys[i]}
			}
		} else {
			for _, key := range keys {
				properties[key] = map[string]interface{}{"type": "string", "description": key}
			}
		}
		return []models.ModelStepTool{
			{Name: "turn_report_progress", Description: "Progress", InputSchema: map[string]interface{}{"type": "object", "properties": properties}, Group: models.ModelStepToolHarness},
			{Name: "lookup", Description: "Look up", InputSchema: map[string]interface{}{"type": "object"}, Group: models.ModelStepToolCore, Capability: "skill.lookup"},
		}
	}
	first := ToolsDigest(build(false))
	for i := 0; i < 20; i++ {
		if got := ToolsDigest(build(i%2 == 1)); got != first {
			t.Fatalf("digest changed: %s != %s", got, first)
		}
	}
	if !strings.HasPrefix(first, "sha256:") || len(first) != len("sha256:")+64 {
		t.Fatalf("digest format = %q", first)
	}
	// Group and Capability are not part of the digest; order and text are.
	tools := build(false)
	tools[1].Group = models.ModelStepToolLoaded
	tools[1].Capability = "other"
	if got := ToolsDigest(tools); got != first {
		t.Fatalf("group/capability changed the digest")
	}
	tools[1].Description = "Look up more"
	if got := ToolsDigest(tools); got == first {
		t.Fatalf("description change kept the digest")
	}
	swapped := build(false)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	if got := ToolsDigest(swapped); got == first {
		t.Fatalf("order change kept the digest")
	}
}

func TestNewStepBindingProviderAndGateway(t *testing.T) {
	cases := []struct {
		binding  Binding
		provider models.ModelStepProvider
		gateway  bool
	}{
		{Binding{Provider: "openai_api", Endpoint: "https://cloud.example/api/v1/llm-gateway/v1/responses", Model: " gpt "}, models.ModelStepProviderResponses, true},
		{Binding{Provider: "anthropic_api", Endpoint: "https://api.anthropic.com", APIKey: "agw.token", Model: "claude"}, models.ModelStepProviderAnthropic, true},
		{Binding{Provider: "anthropic_api", Endpoint: "https://api.anthropic.com", APIKey: "sk-ant", Model: "claude"}, models.ModelStepProviderAnthropic, false},
		{Binding{Provider: "deepseek_api", Endpoint: "https://api.deepseek.com", APIKey: "sk", Model: "deepseek"}, models.ModelStepProviderChat, false},
	}
	for _, tc := range cases {
		got := NewStepBinding(replayProvider{api: tc.provider}, tc.binding, "sha256:s", "sha256:t")
		if got.provider != tc.provider || got.replay != stepReplayRules[tc.provider] || got.gateway != tc.gateway || got.model != strings.TrimSpace(tc.binding.Model) || got.systemDigest != "sha256:s" || got.toolsDigest != "sha256:t" {
			t.Fatalf("NewStepBinding(%+v) = %+v", tc.binding, got)
		}
	}
}

func TestStepEntryConversions(t *testing.T) {
	if got := CompactionText(&models.CompactionEntryView{Summary: "The conversation was compacted.\n\nObjective: x"}); got != "The conversation was compacted.\n\nObjective: x" {
		t.Fatalf("compaction text = %q", got)
	}
	if got := NoteText(&models.NoteEntryView{Kind: "run_context", Text: "card pending"}); got != "[Host note] card pending" {
		t.Fatalf("note text = %q", got)
	}
	if got := AuthorPrefix(&models.EntryAuthor{Kind: models.EntryAuthorPerson, Label: "Ada"}); got != "[Ada]\n" {
		t.Fatalf("author prefix = %q", got)
	}
	if got := AuthorPrefix(nil); got != "" {
		t.Fatalf("nil author prefix = %q", got)
	}
	parts := []models.ContentPart{
		{Type: models.ContentPartText, Text: "line"},
		{Type: models.ContentPartJSON, Value: json.RawMessage("{ \"a\" : [1, 2] }")},
		{Type: models.ContentPartFile, Path: "chat/out.csv", SizeBytes: 2048, Note: "full output"},
		{Type: models.ContentPartImage, MediaType: "image/png", DataBase64: "aGk="},
	}
	if got, want := stepToolResultText(parts, false), "line\n{\"a\":[1,2]}\n[file chat/out.csv (2048 bytes)] full output"; got != want {
		t.Fatalf("tool text = %q, want %q", got, want)
	}
	if got := stepToolResultText(parts, true); !strings.HasSuffix(got, "\n[image omitted]") {
		t.Fatalf("tool text with omitted images = %q", got)
	}
	for state, want := range map[models.ToolEntryState]bool{
		models.ToolEntryCompleted:   false,
		models.ToolEntryError:       true,
		models.ToolEntryInterrupted: true,
	} {
		if got := ToolResultIsError(&models.ToolEntryView{State: state}); got != want {
			t.Fatalf("isError(%s) = %v", state, got)
		}
	}
	if !ToolResultIsError(&models.ToolEntryView{State: models.ToolEntryCompleted, Result: models.ToolResultView{IsError: true}}) {
		t.Fatalf("result IsError ignored")
	}
}

// stepModelChangeView is a model change to the Responses model "gpt".
func stepModelChangeView(id string, sequence int64) models.SessionEntryView {
	return models.SessionEntryView{ID: id, Sequence: sequence, Type: models.SessionEntryModelChange, CreatedAt: time.Now(),
		ModelChange: &models.ModelChangeEntry{FromProvider: string(models.ModelStepProviderResponses), FromModel: "older-model",
			Provider: string(models.ModelStepProviderResponses), Model: "gpt"}}
}
