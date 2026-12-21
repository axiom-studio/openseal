package models

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
)

// ModelStep wire types: one request is one model call. The kernel renders the
// session path, the system spec and the final tool list; the step host returns
// one assistant entry ready to append. The persisted payload types
// (AssistantEntry, ContentPart, ModelToolCall, AssistantNative, ModelStepUsage,
// ModelStopReason, ModelStepProvider) live in pkg/models/agent_session.go.

// v2: tools surfaced by a load carry ModelStepTool.Surface and the surfacing
// tool entry lists them in SessionEntryView.Surfaces; ModelStepSystem no
// longer carries approval hints.
const ModelStepAPIVersion = "openseal.model-step/v2"

type ModelStepPurpose string

const (
	// ModelStepPurposeStep is a normal loop step.
	ModelStepPurposeStep ModelStepPurpose = "step"
	// ModelStepPurposeSummary is a compaction call: same system and tools,
	// tool_choice none, with SummaryInstruction appended as a user message.
	ModelStepPurposeSummary ModelStepPurpose = "summary"
	// ModelStepPurposeExplanation is a failure explanation call; Tools is empty.
	ModelStepPurposeExplanation ModelStepPurpose = "explanation"
	// ModelStepPurposeAcknowledgement is a progress acknowledgement: sessionless
	// (SessionID may be ""), Tools is empty and the entries are in-memory.
	ModelStepPurposeAcknowledgement ModelStepPurpose = "acknowledgement"
)

func (p ModelStepPurpose) Valid() bool {
	switch p {
	case ModelStepPurposeStep, ModelStepPurposeSummary, ModelStepPurposeExplanation, ModelStepPurposeAcknowledgement:
		return true
	}
	return false
}

// ToolFree reports whether the purpose sends no tools.
func (p ModelStepPurpose) ToolFree() bool {
	return p == ModelStepPurposeExplanation || p == ModelStepPurposeAcknowledgement
}

// ErrInvalidModelStepRequest wraps every ModelStepRequest.Validate failure.
var ErrInvalidModelStepRequest = errors.New("invalid model step request")

// ModelStepRequest is the whole input of one model call. Identity is
// StepID + Attempt; the model grant's TurnID and InvocationID are StepID.
type ModelStepRequest struct {
	APIVersion string           `json:"apiVersion"`
	Purpose    ModelStepPurpose `json:"purpose"`
	Scope      Scope            `json:"scope"`
	RunID      string           `json:"runId"`
	StepID     string           `json:"stepId"`
	Attempt    int              `json:"attempt"` // 0-based; forced-compaction retry = 1; logs only
	SessionID  string           `json:"sessionId"`
	// PromptSessionID is the root session of SessionID's fork chain. A forked
	// session renders its parent's path first, so its calls start with the
	// same prompt and must stay on the parent's provider cache shard (and
	// Automatic lane). It is SessionID itself for an unforked session and ""
	// when there is no session.
	PromptSessionID   string                          `json:"promptSessionId,omitempty"`
	AgentID           string                          `json:"agentId"`
	DefinitionID      string                          `json:"definitionId"`
	DefinitionVersion string                          `json:"definitionVersion"`
	ModelCredential   *capability.CredentialReference `json:"modelCredential,omitempty"`
	Model             string                          `json:"model,omitempty"` // requested model; the binding may resolve another
	System            ModelStepSystem                 `json:"system"`
	Tools             []ModelStepTool                 `json:"tools"`
	Entries           []SessionEntryView              `json:"entries"`
	MaxOutputTokens   int64                           `json:"maxOutputTokens,omitempty"` // per-step reservation; 0 = no Run limit
	Stream            ModelStepStream                 `json:"stream"`
	// SummaryInstruction is the kernel's compaction instruction. It is
	// required when Purpose is summary and empty otherwise.
	SummaryInstruction string `json:"summaryInstruction,omitempty"`
	// Routing is the Run's preference for a model the gateway picks
	// (Automatic); nil keeps the Agent's own. It never picks a model.
	Routing *ModelStepRouting `json:"routing,omitempty"`
	// ReasoningSteps, when positive, replays provider reasoning of only the
	// newest 1 to ReasoningSteps assistant entries, the boundary moving
	// ReasoningSteps entries at a time, on APIs that allow leaving older
	// reasoning out (Responses). The binding's FullSteps sets it.
	ReasoningSteps int `json:"reasoningSteps,omitempty"`
}

// ModelStepRouting is a Run's routing preference for its model steps.
type ModelStepRouting struct {
	// Priority names an Automatic priority preset ("speed") that replaces
	// the Agent's saved priority for these steps. The host maps the name to
	// its weights and refuses a name it does not know.
	Priority string `json:"priority"`
	// Step is what the Run already knows about its steps, so the gateway
	// routes by it instead of assessing each step itself; nil leaves the
	// assessment to the gateway.
	Step *ModelStepRoutingStep `json:"step,omitempty"`
}

// ModelStepRoutingStep describes a Run's model steps to the gateway's
// router: the kind of work and its difficulty, as the router names them,
// and how long an answer is expected to be. The host forwards the names and
// the gateway refuses ones it does not know.
type ModelStepRoutingStep struct {
	Kind       string `json:"kind"`
	Difficulty string `json:"difficulty"`
	// AnswerTokens is the expected answer length the router times each
	// model by; 0 keeps the gateway's default.
	AnswerTokens int `json:"answerTokens,omitempty"`
	// Effort is the reasoning effort the steps must run at, by the router's
	// name ("none"); Automatic then routes only to models that offer it.
	// "" lets Automatic choose the effort.
	Effort string `json:"effort,omitempty"`
	// ServiceTier is the provider processing tier the steps ask for
	// ("priority": faster first tokens at a higher price); "" keeps the
	// provider's default.
	ServiceTier string `json:"serviceTier,omitempty"`
}

const (
	// maximumRoutingNameLength bounds a priority preset, kind, difficulty,
	// effort or service tier name.
	maximumRoutingNameLength = 32
	// MaximumRoutingAnswerTokens bounds an expected answer length.
	MaximumRoutingAnswerTokens = 100000
)

// Clone returns a deep copy of r.
func (r *ModelStepRouting) Clone() *ModelStepRouting {
	if r == nil {
		return nil
	}
	clone := *r
	if r.Step != nil {
		step := *r.Step
		clone.Step = &step
	}
	return &clone
}

func routingName(name string) bool {
	return len(name) > 0 && len(name) <= maximumRoutingNameLength && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") == ""
}

func (r *ModelStepRouting) validate() error {
	if r == nil {
		return nil
	}
	if !routingName(r.Priority) {
		return invalidModelStep("routing priority %q is not a preset name", r.Priority)
	}
	if s := r.Step; s != nil {
		if !routingName(s.Kind) || !routingName(s.Difficulty) {
			return invalidModelStep("routing step %q/%q is not a kind and difficulty name", s.Kind, s.Difficulty)
		}
		if s.AnswerTokens < 0 || s.AnswerTokens > MaximumRoutingAnswerTokens {
			return invalidModelStep("routing answer length %d is out of range", s.AnswerTokens)
		}
		if s.Effort != "" && !routingName(s.Effort) {
			return invalidModelStep("routing effort %q is not an effort name", s.Effort)
		}
		if s.ServiceTier != "" && !routingName(s.ServiceTier) {
			return invalidModelStep("routing service tier %q is not a tier name", s.ServiceTier)
		}
	}
	return nil
}

type ModelStepSystem struct {
	// Kernel-authored, stable for the session: persona, channel rules,
	// routine-script rules, chat-files instruction, spoken style, Team rules.
	AgentInstructions []string            `json:"agentInstructions,omitempty"`
	SkillPrompts      []HostedSkillPrompt `json:"skillPrompts,omitempty"`
	// Kernel-authored named sections, rendered in the given order.
	Sections []ModelStepSystemSection `json:"sections,omitempty"`
}

type ModelStepSystemSection struct {
	ID    string `json:"id"`    // [a-z0-9_.-]{1,64}, unique
	Title string `json:"title"` // rendered as "## <Title>"
	Text  string `json:"text"`
}

type ModelStepStream struct {
	AnswerPreview        bool `json:"answerPreview,omitempty"`
	ExternalChannelReply bool `json:"externalChannelReply,omitempty"`
	Spoken               bool `json:"spoken,omitempty"`
}

// ---------------------------------------------------------------------------
// Entry views (the rendered path)

// SessionEntryView is one rendered session entry. The kernel sends entries in
// render order: the latest compaction (if any), its kept tail by sequence,
// then every later entry by sequence.
type SessionEntryView struct {
	ID          string               `json:"id"`
	Sequence    int64                `json:"sequence"`
	Type        SessionEntryType     `json:"type"`
	CreatedAt   time.Time            `json:"createdAt"`
	User        *UserEntryView       `json:"user,omitempty"`
	Assistant   *AssistantEntry      `json:"assistant,omitempty"` // Limits is nil in a view
	Tool        *ToolEntryView       `json:"tool,omitempty"`
	Compaction  *CompactionEntryView `json:"compaction,omitempty"`
	Note        *NoteEntryView       `json:"note,omitempty"`
	ModelChange *ModelChangeEntry    `json:"modelChange,omitempty"`
	// Surfaces names, in order, the tools that became callable after this
	// entry (each listed tool has Surface == this entry's id). Only a
	// completed tool entry carries it.
	Surfaces []string `json:"surfaces,omitempty"`
}

const (
	EntryAuthorPerson = "person"
	EntryAuthorAgent  = "agent"
)

type EntryAuthor struct {
	Kind  string `json:"kind"` // person | agent
	ID    string `json:"id,omitempty"`
	Label string `json:"label"` // display name used for attribution
}

type UserEntryView struct {
	Author  *EntryAuthor  `json:"author,omitempty"` // nil = the Run's requester
	Content []ContentPart `json:"content"`
}

type ToolEntryView struct {
	CallID       string          `json:"callId"`
	Name         string          `json:"name"`
	Arguments    json.RawMessage `json:"arguments"`
	State        ToolEntryState  `json:"state"` // always terminal
	Result       ToolResultView  `json:"result"`
	ActionCallID string          `json:"actionCallId,omitempty"`
}

type ToolResultView struct {
	Content []ContentPart `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type CompactionEntryView struct {
	Summary          string `json:"summary"` // kernel-rendered (CompactionSummaryText)
	FirstKeptEntryID string `json:"firstKeptEntryId,omitempty"`
	TokensBefore     int64  `json:"tokensBefore"`
}

type NoteEntryView struct {
	Kind string `json:"kind"` // kernel tag, not rendered
	Text string `json:"text"`
}

// ---------------------------------------------------------------------------
// Result

type ModelStepResult struct {
	APIVersion string         `json:"apiVersion"`
	StepID     string         `json:"stepId"`
	Assistant  AssistantEntry `json:"assistant"` // summary: Text is the summary, no tool calls
	// Narration is the text before the first tool call; "" when there are none.
	Narration string              `json:"narration,omitempty"`
	Model     ModelStepModelInfo  `json:"model"`
	Render    ModelStepRenderInfo `json:"render"`
}

type ModelStepModelInfo struct {
	Provider         ModelStepProvider `json:"provider"`
	Model            string            `json:"model"`
	ContextTokens    int64             `json:"contextTokens,omitempty"`    // 0 = unknown
	InputLimitTokens int64             `json:"inputLimitTokens,omitempty"` // 0 = unknown
	MaxOutputTokens  int64             `json:"maxOutputTokens,omitempty"`  // effective per-call cap used
}

type ModelStepRenderInfo struct {
	EstimatedInputTokens int64 `json:"estimatedInputTokens"`
	// ReasoningCutoffSequence is the highest entry sequence whose reasoning was
	// not replayed; 0 = none dropped.
	ReasoningCutoffSequence int64 `json:"reasoningCutoffSequence,omitempty"`
	ImagesOmitted           bool  `json:"imagesOmitted,omitempty"`
}

// ---------------------------------------------------------------------------
// Validation

// MaxModelStepMediaBytes is the decoded cap of one view image (1 MiB).
const MaxModelStepMediaBytes = 1 << 20

// MaxModelImageSourceBytes is the largest image read for a model (16 MiB),
// whatever it came from: a chat file, a stored artifact or an image a Skill
// action returned. Every one is scaled the same way to fit
// MaxModelStepMediaBytes before it is sent, so a phone photo or a screenshot
// is seen instead of skipped.
const MaxModelImageSourceBytes = 16 << 20

var (
	modelStepToolNamePattern  = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	modelStepSectionIDPattern = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
)

// ValidModelStepToolName reports whether name is a tool name every model
// provider accepts.
func ValidModelStepToolName(name string) bool {
	return modelStepToolNamePattern.MatchString(name)
}

func invalidModelStep(format string, args ...interface{}) error {
	return fmt.Errorf("%w: %s", ErrInvalidModelStepRequest, fmt.Sprintf(format, args...))
}

// Validate checks a request before the kernel sends it and when the host
// receives it. It returns the first error, in the order: identity, tools,
// system sections, entries, tool pairing, content parts, purpose rules.
func (r ModelStepRequest) Validate() error {
	if err := r.validateIdentity(); err != nil {
		return err
	}
	if err := r.validateTools(); err != nil {
		return err
	}
	if err := r.validateSections(); err != nil {
		return err
	}
	compacted, err := r.validateEntries()
	if err != nil {
		return err
	}
	if err := validateModelStepToolPairing(r.Entries, compacted); err != nil {
		return err
	}
	if err := r.validateSurfaces(); err != nil {
		return err
	}
	if err := r.validateContent(); err != nil {
		return err
	}
	if r.Purpose == ModelStepPurposeSummary && len(r.Entries) < 2 {
		return invalidModelStep("a summary step needs at least two entries")
	}
	return nil
}

func (r ModelStepRequest) validateIdentity() error {
	if r.APIVersion != ModelStepAPIVersion {
		return invalidModelStep("apiVersion %q is not %q", r.APIVersion, ModelStepAPIVersion)
	}
	if !r.Purpose.Valid() {
		return invalidModelStep("unknown purpose %q", r.Purpose)
	}
	if err := r.Scope.Validate(); err != nil {
		return invalidModelStep("scope: %v", err)
	}
	for _, field := range []struct{ name, value string }{
		{"runId", r.RunID}, {"stepId", r.StepID}, {"agentId", r.AgentID},
	} {
		if strings.TrimSpace(field.value) == "" {
			return invalidModelStep("%s is required", field.name)
		}
	}
	if strings.TrimSpace(r.SessionID) == "" && r.Purpose != ModelStepPurposeAcknowledgement {
		return invalidModelStep("sessionId is required unless the purpose is acknowledgement")
	}
	if r.Attempt < 0 {
		return invalidModelStep("attempt is negative")
	}
	if r.MaxOutputTokens < 0 {
		return invalidModelStep("maxOutputTokens is negative")
	}
	if err := r.Routing.validate(); err != nil {
		return err
	}
	if r.Purpose == ModelStepPurposeSummary {
		if strings.TrimSpace(r.SummaryInstruction) == "" {
			return invalidModelStep("a summary step needs summaryInstruction")
		}
	} else if r.SummaryInstruction != "" {
		return invalidModelStep("summaryInstruction is only for summary steps")
	}
	return nil
}

func (r ModelStepRequest) validateTools() error {
	if r.Purpose.ToolFree() && len(r.Tools) > 0 {
		return invalidModelStep("a %s step sends no tools", r.Purpose)
	}
	names := make(map[string]bool, len(r.Tools))
	lastRank := 0
	for i, tool := range r.Tools {
		if !ValidModelStepToolName(tool.Name) {
			return invalidModelStep("tool %d has invalid name %q", i, tool.Name)
		}
		if names[tool.Name] {
			return invalidModelStep("duplicate tool name %q", tool.Name)
		}
		names[tool.Name] = true
		rank := tool.Group.Rank()
		if rank == 0 {
			return invalidModelStep("tool %q has unknown group %q", tool.Name, tool.Group)
		}
		if rank < lastRank {
			return invalidModelStep("tool %q (group %s) is out of order; groups run harness, core, loaded", tool.Name, tool.Group)
		}
		lastRank = rank
		if schemaType, _ := tool.InputSchema["type"].(string); schemaType != "object" {
			return invalidModelStep("tool %q input schema must have type object", tool.Name)
		}
	}
	return nil
}

// validateSurfaces checks the surfaced tools against the entries: only a
// loaded tool has a Surface, and it names a completed tool entry that lists
// it; every name an entry lists is a tool with that Surface, listed once; and
// within the loaded group the tools callable from the start come first, then
// the surfaced tools in (entry position, index in Surfaces) order.
func (r ModelStepRequest) validateSurfaces() error {
	tools := make(map[string]ModelStepTool, len(r.Tools))
	var surfaced []string
	for _, tool := range r.Tools {
		tools[tool.Name] = tool
		if tool.Surface == "" {
			if len(surfaced) > 0 && tool.Group == ModelStepToolLoaded {
				return invalidModelStep("tool %q is callable from the start but follows surfaced tools", tool.Name)
			}
			continue
		}
		if tool.Group != ModelStepToolLoaded {
			return invalidModelStep("tool %q (group %s) has a surface; only loaded tools do", tool.Name, tool.Group)
		}
		surfaced = append(surfaced, tool.Name)
	}
	listed := make(map[string]bool, len(surfaced))
	var order []string
	for i := range r.Entries {
		entry := &r.Entries[i]
		if len(entry.Surfaces) == 0 {
			continue
		}
		if entry.Type != SessionEntryTool || entry.Tool.State != ToolEntryCompleted {
			return invalidModelStep("entry %s surfaces tools but is not a completed tool entry", entry.ID)
		}
		for _, name := range entry.Surfaces {
			tool, ok := tools[name]
			if !ok || tool.Surface != entry.ID {
				return invalidModelStep("entry %s surfaces %q, which is not a tool with that surface", entry.ID, name)
			}
			if listed[name] {
				return invalidModelStep("tool %q is surfaced twice", name)
			}
			listed[name] = true
			order = append(order, name)
		}
	}
	if len(order) != len(surfaced) {
		for _, name := range surfaced {
			if !listed[name] {
				return invalidModelStep("tool %q surfaces at %q, which lists no such tool", name, tools[name].Surface)
			}
		}
	}
	for i := range order {
		if order[i] != surfaced[i] {
			return invalidModelStep("surfaced tool %q is out of order; surfaced tools follow their entries", surfaced[i])
		}
	}
	return nil
}

func (r ModelStepRequest) validateSections() error {
	seen := make(map[string]bool, len(r.System.Sections))
	for i, section := range r.System.Sections {
		if !modelStepSectionIDPattern.MatchString(section.ID) {
			return invalidModelStep("system section %d has invalid id %q", i, section.ID)
		}
		if seen[section.ID] {
			return invalidModelStep("duplicate system section id %q", section.ID)
		}
		seen[section.ID] = true
	}
	return nil
}

func (v *SessionEntryView) payloadCount() int {
	n := 0
	for _, set := range []bool{v.User != nil, v.Assistant != nil, v.Tool != nil, v.Compaction != nil, v.Note != nil, v.ModelChange != nil} {
		if set {
			n++
		}
	}
	return n
}

func (v *SessionEntryView) payloadMatchesType() bool {
	switch v.Type {
	case SessionEntryUser:
		return v.User != nil
	case SessionEntryAssistant:
		return v.Assistant != nil
	case SessionEntryTool:
		return v.Tool != nil
	case SessionEntryCompaction:
		return v.Compaction != nil
	case SessionEntryNote:
		return v.Note != nil
	case SessionEntryModelChange:
		return v.ModelChange != nil
	}
	return false
}

// validateEntries checks ids, payloads and render order. It reports whether
// the path starts with a compaction entry.
func (r ModelStepRequest) validateEntries() (bool, error) {
	if len(r.Entries) == 0 {
		return false, invalidModelStep("entries are required")
	}
	ids := make(map[string]bool, len(r.Entries))
	compacted := false
	for i := range r.Entries {
		entry := &r.Entries[i]
		if strings.TrimSpace(entry.ID) == "" {
			return false, invalidModelStep("entry %d needs an id", i)
		}
		if ids[entry.ID] {
			return false, invalidModelStep("duplicate entry id %q", entry.ID)
		}
		ids[entry.ID] = true
		if entry.Sequence <= 0 {
			return false, invalidModelStep("entry %s needs a positive sequence", entry.ID)
		}
		if !entry.Type.Valid() {
			return false, invalidModelStep("entry %s has unknown type %q", entry.ID, entry.Type)
		}
		if entry.payloadCount() != 1 || !entry.payloadMatchesType() {
			return false, invalidModelStep("entry %s needs exactly the %s payload", entry.ID, entry.Type)
		}
		if entry.Type == SessionEntryCompaction {
			if i != 0 {
				return false, invalidModelStep("compaction entry %s must be the first entry", entry.ID)
			}
			compacted = true
		}
		if err := entry.validatePayload(); err != nil {
			return false, err
		}
	}

	rest := r.Entries
	if compacted {
		rest = r.Entries[1:]
	}
	if len(rest) > 0 && rest[0].Type == SessionEntryTool {
		return false, invalidModelStep("entry %s: the path cannot start with a tool entry", rest[0].ID)
	}
	if compacted {
		compactionSequence := r.Entries[0].Sequence
		pastCompaction := false
		var previous int64
		for i := range rest {
			entry := &rest[i]
			if entry.Sequence == compactionSequence {
				return false, invalidModelStep("entry %s repeats the compaction sequence", entry.ID)
			}
			after := entry.Sequence > compactionSequence
			if pastCompaction && !after {
				return false, invalidModelStep("entry %s: the kept tail must come before entries after the compaction", entry.ID)
			}
			if after && !pastCompaction {
				pastCompaction = true
			} else if i > 0 && entry.Sequence <= previous {
				return false, invalidModelStep("entry %s is out of sequence order", entry.ID)
			}
			previous = entry.Sequence
		}
		if keep := r.Entries[0].Compaction.FirstKeptEntryID; keep != "" {
			if len(rest) == 0 || rest[0].ID != keep || rest[0].Sequence > compactionSequence {
				return false, invalidModelStep("compaction keeps %s but the kept tail does not start there", keep)
			}
		}
		return true, nil
	}
	for i := 1; i < len(rest); i++ {
		if rest[i].Sequence <= rest[i-1].Sequence {
			return false, invalidModelStep("entry %s is out of sequence order", rest[i].ID)
		}
	}
	return false, nil
}

// validatePayload checks the shape of the one payload; content parts are
// checked later (validateContent).
func (v *SessionEntryView) validatePayload() error {
	switch v.Type {
	case SessionEntryUser:
		if author := v.User.Author; author != nil {
			if author.Kind != EntryAuthorPerson && author.Kind != EntryAuthorAgent {
				return invalidModelStep("entry %s: unknown author kind %q", v.ID, author.Kind)
			}
			if strings.TrimSpace(author.Label) == "" {
				return invalidModelStep("entry %s: author needs a label", v.ID)
			}
		}
		if len(v.User.Content) == 0 {
			return invalidModelStep("user entry %s has no content", v.ID)
		}
	case SessionEntryAssistant:
		if v.Assistant.Limits != nil {
			return invalidModelStep("assistant entry %s: limits are kernel-only and not sent", v.ID)
		}
		if err := v.Assistant.Validate(); err != nil {
			return invalidModelStep("assistant entry %s: %v", v.ID, err)
		}
	case SessionEntryTool:
		tool := v.Tool
		if strings.TrimSpace(tool.CallID) == "" || strings.TrimSpace(tool.Name) == "" {
			return invalidModelStep("tool entry %s needs callId and name", v.ID)
		}
		if err := ValidateToolArguments("tool entry "+v.ID+" arguments", tool.Arguments); err != nil {
			return invalidModelStep("%v", err)
		}
		if !tool.State.Terminal() {
			return invalidModelStep("tool entry %s is %q; only finished tool entries are sent", v.ID, tool.State)
		}
		if tool.Result.IsError == (tool.State == ToolEntryCompleted) {
			return invalidModelStep("tool entry %s: isError disagrees with state %s", v.ID, tool.State)
		}
	case SessionEntryCompaction:
		if strings.TrimSpace(v.Compaction.Summary) == "" {
			return invalidModelStep("compaction entry %s needs a summary", v.ID)
		}
		if v.Compaction.TokensBefore < 0 {
			return invalidModelStep("compaction entry %s has negative tokensBefore", v.ID)
		}
	case SessionEntryNote:
		if strings.TrimSpace(v.Note.Text) == "" {
			return invalidModelStep("note entry %s needs text", v.ID)
		}
	case SessionEntryModelChange:
		if strings.TrimSpace(v.ModelChange.Provider) == "" || strings.TrimSpace(v.ModelChange.Model) == "" {
			return invalidModelStep("model_change entry %s needs provider and model", v.ID)
		}
	}
	return nil
}

// validateModelStepToolPairing: every assistant tool call has exactly one
// later tool entry before the next assistant entry, and every tool entry
// answers a call of the latest preceding assistant entry.
func validateModelStepToolPairing(entries []SessionEntryView, compacted bool) error {
	if compacted {
		entries = entries[1:]
	}
	var assistant *SessionEntryView
	answered := map[string]bool{}
	closeAssistant := func() error {
		if assistant == nil {
			return nil
		}
		for _, call := range assistant.Assistant.ToolCalls {
			if !answered[call.ID] {
				return invalidModelStep("tool call %s of assistant entry %s has no tool entry", call.ID, assistant.ID)
			}
		}
		return nil
	}
	for i := range entries {
		entry := &entries[i]
		switch entry.Type {
		case SessionEntryAssistant:
			if err := closeAssistant(); err != nil {
				return err
			}
			assistant = entry
			answered = make(map[string]bool, len(entry.Assistant.ToolCalls))
		case SessionEntryTool:
			callID := entry.Tool.CallID
			if assistant == nil || !assistantHasCall(assistant.Assistant, callID) {
				return invalidModelStep("tool entry %s answers no call of the preceding assistant entry", entry.ID)
			}
			if answered[callID] {
				return invalidModelStep("tool entry %s answers call %s a second time", entry.ID, callID)
			}
			answered[callID] = true
		}
	}
	return closeAssistant()
}

func assistantHasCall(a *AssistantEntry, callID string) bool {
	for _, call := range a.ToolCalls {
		if call.ID == callID {
			return true
		}
	}
	return false
}

func (r ModelStepRequest) validateContent() error {
	for i := range r.Entries {
		entry := &r.Entries[i]
		var (
			parts  []ContentPart
			limits ContentPartLimits
		)
		switch entry.Type {
		case SessionEntryUser:
			parts = entry.User.Content
			limits = ContentPartLimits{Field: "user entry " + entry.ID + " content", MaxParts: MaxUserEntryParts, MaxContent: MaxUserEntryContentBytes, MaxFileParts: MaxUserEntryFileParts, AllowDataBytes: true}
		case SessionEntryTool:
			parts = entry.Tool.Result.Content
			limits = ContentPartLimits{Field: "tool entry " + entry.ID + " result", MaxParts: MaxToolResultParts, MaxContent: MaxToolResultContentBytes, AllowDataBytes: true}
		default:
			continue
		}
		if _, err := ValidateContentParts(parts, limits); err != nil {
			return invalidModelStep("%v", err)
		}
		for j, part := range parts {
			if err := validateModelStepMedia(part); err != nil {
				return invalidModelStep("%s part %d: %v", limits.Field, j, err)
			}
		}
	}
	return nil
}

// validateModelStepMedia applies the host media rules to a view part: only
// image parts carry bytes, and every view image carries 1 byte .. 1 MiB.
func validateModelStepMedia(part ContentPart) error {
	if part.Type != ContentPartImage {
		if part.DataBase64 != "" {
			return errors.New("only image parts carry dataBase64")
		}
		return nil
	}
	decoded, err := base64.StdEncoding.DecodeString(part.DataBase64)
	if err != nil || len(decoded) == 0 {
		return errors.New("image needs base64 data")
	}
	if len(decoded) > MaxModelStepMediaBytes {
		return fmt.Errorf("image is %d bytes (max %d)", len(decoded), MaxModelStepMediaBytes)
	}
	return nil
}

// HostedSkillPrompt is an immutable, already-authorized prompt projection. It
// contains no binding configuration or credential value.
type HostedSkillPrompt struct {
	SkillID         string `json:"skillId"`
	Version         string `json:"version"`
	BindingID       string `json:"bindingId,omitempty"`
	BindingRevision int64  `json:"bindingRevision,omitempty"`
	Reference       string `json:"reference"`
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	Instructions    string `json:"instructions"`
}
