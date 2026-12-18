package llm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

// stepBinding is what a model step is about to be rendered for: the provider
// API, the bound model and the prefix digests. reasoningCutoff compares every
// stored assistant entry against it.
type stepBinding struct {
	provider     models.ModelStepProvider
	model        string // binding model
	gateway      bool   // produced through the AxiomCloud gateway
	systemDigest string
	toolsDigest  string
}

// newStepBinding describes a resolved provider binding for one step.
func newStepBinding(binding Binding, systemDigest, toolsDigest string) stepBinding {
	return stepBinding{
		provider:     ProviderAPI(binding),
		model:        strings.TrimSpace(binding.Model),
		gateway:      stepBindingUsesGateway(binding),
		systemDigest: systemDigest,
		toolsDigest:  toolsDigest,
	}
}

// ProviderAPI names the provider API a binding is called through: OpenAI
// credentials use Responses, Anthropic credentials use Messages, and every
// other credential (DeepSeek, Groq, Mistral, Azure, ...) uses Chat
// Completions.
func ProviderAPI(binding Binding) models.ModelStepProvider {
	switch binding.Provider {
	case CredentialOpenAI:
		return models.ModelStepProviderResponses
	case CredentialAnthropic:
		return models.ModelStepProviderAnthropic
	default:
		return models.ModelStepProviderChat
	}
}

// stepBindingUsesGateway reports whether calls go through the AxiomCloud LLM
// gateway, either by its endpoint or by a gateway grant token.
func stepBindingUsesGateway(binding Binding) bool {
	return strings.Contains(binding.Endpoint, "/llm-gateway/") || strings.HasPrefix(binding.APIKey, "agw.")
}

// modelStepDigest is the "sha256:<hex>" digest used for the system text and
// the tool list.
func modelStepDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ToolsDigest digests the tools callable from the start of the path
// (section 06 §4.4): the JSON of name, description and input schema per tool
// with Surface "", in list order. Surfaced tools are left out, so a load does
// not change the digest and does not drop Anthropic reasoning (Anthropic
// declares them deferred, outside the signed tool set). Map keys are sorted by
// encoding/json, so the digest does not depend on map order. Group and
// Capability are not part of it.
func ToolsDigest(tools []models.ModelStepTool) string {
	tools = stepStartTools(tools)
	type digestTool struct {
		Name        string      `json:"name"`
		Description string      `json:"description"`
		InputSchema interface{} `json:"inputSchema"`
	}
	list := make([]digestTool, 0, len(tools))
	for _, tool := range tools {
		list = append(list, digestTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	data, err := json.Marshal(list)
	if err != nil {
		// Validate guarantees JSON-object schemas; a schema that cannot be
		// marshalled cannot be sent either, so digest the error text to
		// still produce a stable, distinct value.
		data = []byte("unmarshalable:" + err.Error())
	}
	return modelStepDigest(data)
}

const (
	// stepGatewayReasoningTTL is how long reasoning stays replayable through
	// the gateway; the gateway keeps Responses provenance for 24 hours.
	stepGatewayReasoningTTL = 23 * time.Hour
	// stepGatewayEncryptedReasoningCap is the most encrypted reasoning items
	// the gateway accepts in one request.
	stepGatewayEncryptedReasoningCap = 128
)

// reasoningCutoff returns the highest Sequence whose reasoning must not be
// replayed; every assistant entry with Sequence <= cutoff renders without
// reasoning. 0 = replay all eligible reasoning.
//
// The cutoff is the maximum of every value an entry forces (section 06 §6),
// so the reasoning that is dropped is always a leading run by sequence.
func reasoningCutoff(entries []models.SessionEntryView, current stepBinding, now time.Time, dropAll bool) int64 {
	var maxSequence, compactionSequence, lastUserSequence int64
	for i := range entries {
		entry := &entries[i]
		if entry.Sequence > maxSequence {
			maxSequence = entry.Sequence
		}
		switch entry.Type {
		case models.SessionEntryCompaction:
			if entry.Sequence > compactionSequence {
				compactionSequence = entry.Sequence
			}
		case models.SessionEntryUser:
			if entry.Sequence > lastUserSequence {
				lastUserSequence = entry.Sequence
			}
		}
	}
	// (g) the recovery retry drops everything. A17: the gateway rejects
	// Anthropic signatures, so Anthropic reasoning is never replayed through
	// it.
	if dropAll || (current.gateway && current.provider == models.ModelStepProviderAnthropic) {
		return maxSequence
	}

	var cutoff int64
	force := func(sequence int64) {
		if sequence > cutoff {
			cutoff = sequence
		}
	}
	gatewayResponses := current.gateway && current.provider == models.ModelStepProviderResponses
	var assistants []*models.SessionEntryView
	for i := range entries {
		entry := &entries[i]
		switch entry.Type {
		case models.SessionEntryModelChange:
			// (a) an explicit model change.
			force(entry.Sequence)
			continue
		case models.SessionEntryAssistant:
		default:
			continue
		}
		if entry.Assistant == nil {
			continue
		}
		assistants = append(assistants, entry)
		assistant := entry.Assistant
		s := entry.Sequence
		// (a) model or provider changed.
		if !sameStepProvider(assistant.Provider, current.provider) || !strings.EqualFold(strings.TrimSpace(assistant.Model), strings.TrimSpace(current.model)) {
			force(s)
			continue
		}
		// (b) Anthropic signatures bind the system prompt and the tool set.
		if current.provider == models.ModelStepProviderAnthropic &&
			(assistant.SystemDigest != current.systemDigest || assistant.ToolsDigest != current.toolsDigest) {
			force(s)
			continue
		}
		// (c) the kept tail before a compaction.
		if compactionSequence > 0 && s < compactionSequence {
			force(s)
			continue
		}
		// (d) gateway provenance expired.
		if gatewayResponses && now.Sub(entry.CreatedAt) > stepGatewayReasoningTTL {
			force(s)
			continue
		}
		// (f) chat reasoning belongs to the current exchange only.
		if current.provider == models.ModelStepProviderChat && s < lastUserSequence {
			force(s)
		}
	}
	// (e) the gateway accepts at most 128 encrypted reasoning items. The
	// reasoning still replayed is dropped oldest first in whole blocks of
	// half the cap, so the cutoff moves only once per 64 new items instead
	// of on every step: each move rewrites an early assistant entry and
	// ends the cached prefix there.
	if gatewayResponses {
		force(gatewayReasoningCapCutoff(assistants, current, cutoff))
	}
	return cutoff
}

// gatewayReasoningCapCutoff is rule (e): the cutoff that keeps the encrypted
// reasoning replayed after cutoff within stepGatewayEncryptedReasoningCap, or
// 0 when it already fits. With T items replayable, the oldest D items are
// dropped, D being T-cap rounded up to a whole block, and the cutoff is the
// first assistant entry by which D items are dropped. It depends only on T,
// so it stays put until T crosses the next block.
func gatewayReasoningCapCutoff(assistants []*models.SessionEntryView, current stepBinding, cutoff int64) int64 {
	const block = stepGatewayEncryptedReasoningCap / 2
	counts := make([]int, len(assistants))
	total := 0
	for i, entry := range assistants {
		if entry.Sequence <= cutoff || !sameStepProvider(entry.Assistant.Provider, current.provider) {
			continue
		}
		counts[i] = encryptedReasoningItems(entry.Assistant.Native)
		total += counts[i]
	}
	if total <= stepGatewayEncryptedReasoningCap {
		return 0
	}
	drop := (total - stepGatewayEncryptedReasoningCap + block - 1) / block * block
	dropped := 0
	for i, entry := range assistants {
		dropped += counts[i]
		if dropped >= drop {
			return entry.Sequence
		}
	}
	return assistants[len(assistants)-1].Sequence
}

func sameStepProvider(a, b models.ModelStepProvider) bool {
	return strings.EqualFold(strings.TrimSpace(string(a)), strings.TrimSpace(string(b)))
}

// encryptedReasoningItems counts Responses reasoning items that carry
// encrypted content.
func encryptedReasoningItems(native *models.AssistantNative) int {
	if native == nil {
		return 0
	}
	count := 0
	for _, raw := range native.Responses {
		var item struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Type == "reasoning" && item.EncryptedContent != "" {
			count++
		}
	}
	return count
}

// stepReplaysReasoning reports whether an assistant entry is rendered with
// its provider-native reasoning: it was produced by the current provider and
// lies after the cutoff.
func stepReplaysReasoning(entry *models.SessionEntryView, current stepBinding, cutoff int64) bool {
	return entry != nil && entry.Assistant != nil && entry.Sequence > cutoff &&
		sameStepProvider(entry.Assistant.Provider, current.provider)
}

// anthropicReplayBlocks returns an Anthropic assistant entry's native blocks
// in order, without thinking and redacted_thinking blocks unless reasoning is
// replayed. A block that cannot be read is kept as is.
func anthropicReplayBlocks(native *models.AssistantNative, keepReasoning bool) []json.RawMessage {
	if native == nil {
		return nil
	}
	blocks := make([]json.RawMessage, 0, len(native.Anthropic))
	for _, raw := range native.Anthropic {
		if !keepReasoning {
			var block struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &block) == nil && (block.Type == "thinking" || block.Type == "redacted_thinking") {
				continue
			}
		}
		blocks = append(blocks, raw)
	}
	return blocks
}

// Shared entry conversions (section 06 §7), used by every provider adapter.

const ImageOmittedText = "[image omitted]"

// stepAuthorPrefix is the attribution line that opens a user entry written by
// someone other than the Run's requester.
func stepAuthorPrefix(author *models.EntryAuthor) string {
	if author == nil || strings.TrimSpace(author.Label) == "" {
		return ""
	}
	return "[" + author.Label + "]\n"
}

// stepNoteText is the user-role text of a kernel note.
func stepNoteText(note *models.NoteEntryView) string {
	if note == nil {
		return ""
	}
	return "[Host note] " + note.Text
}

// stepCompactionText is the user-role text of a compaction entry. The kernel
// already rendered it (CompactionSummaryText), so it is sent verbatim.
func stepCompactionText(compaction *models.CompactionEntryView) string {
	if compaction == nil {
		return ""
	}
	return compaction.Summary
}

// stepPartText renders a non-image content part as text. ok is false for
// image parts, which each adapter renders in its own form (or replaces with
// stepImageOmittedText).
func stepPartText(part models.ContentPart) (text string, ok bool) {
	switch part.Type {
	case models.ContentPartText:
		return part.Text, true
	case models.ContentPartJSON:
		var compact bytes.Buffer
		if err := json.Compact(&compact, part.Value); err != nil {
			return string(part.Value), true
		}
		return compact.String(), true
	case models.ContentPartFile:
		line := "[file " + part.Path + " (" + strconv.FormatInt(part.SizeBytes, 10) + " bytes)]"
		if note := strings.TrimSpace(part.Note); note != "" {
			line += " " + note
		}
		return line, true
	case models.ContentPartImage:
		return "", false
	default:
		return "", true
	}
}

// stepToolResultIsError reports whether a tool entry renders as an error
// result: the result says so, or the call ended in error or was interrupted.
func stepToolResultIsError(tool *models.ToolEntryView) bool {
	if tool == nil {
		return false
	}
	return tool.Result.IsError || tool.State == models.ToolEntryError || tool.State == models.ToolEntryInterrupted
}

// stepToolResultText joins a tool result's non-image parts with "\n". When
// omitImages is set, every image part becomes stepImageOmittedText in place.
func stepToolResultText(parts []models.ContentPart, omitImages bool) string {
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		text, ok := stepPartText(part)
		if !ok {
			if !omitImages {
				continue
			}
			text = ImageOmittedText
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n")
}
