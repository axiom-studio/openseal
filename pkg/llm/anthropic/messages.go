package anthropic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	anthropicoption "github.com/anthropics/anthropic-sdk-go/option"
	anthropicparam "github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// Messages calls the Anthropic Messages API for one model step
// (section 06 §7.1).
type Messages struct{}

var _ llm.StepProvider = Messages{}

func (Messages) API() models.ModelStepProvider { return models.ModelStepProviderAnthropic }

// Replay: the gateway rejects Anthropic signatures, and a signature binds
// the system prompt and the tool set.
func (Messages) Replay() llm.ReplayRules {
	return llm.ReplayRules{GatewayDropsAll: true, SignsPrefix: true}
}

// OutputCap is the required max_tokens (anthropicStepMaxTokens); a call
// with no known limit is refused before it is sent.
func (Messages) OutputCap(c llm.Call) (int64, llm.OutputLimitSource, error) {
	tokens, source := anthropicStepMaxTokens(c)
	if tokens == 0 {
		return 0, "", anthropicOutputLimitUnknown(c.Binding)
	}
	return tokens, source, nil
}

func (Messages) Render(c llm.Call) (any, int, int, error) {
	params, images, imageBytes, err := renderAnthropicStep(c)
	if err != nil {
		return nil, 0, 0, err
	}
	return params, images, imageBytes, nil
}

func (Messages) Call(ctx context.Context, c llm.Call) (*llm.Outcome, error) {
	params, _, _, err := renderAnthropicStep(c)
	if err != nil {
		return nil, err
	}
	baseURL, err := llm.SDKBaseURL(c.Binding.Endpoint, "/v1/messages")
	if err != nil {
		return nil, err
	}
	client := anthropic.NewClient(anthropicoption.WithAPIKey(c.Binding.APIKey), anthropicoption.WithBaseURL(baseURL),
		anthropicoption.WithHTTPClient(c.Client), anthropicoption.WithMaxRetries(0))
	return streamAnthropicStep(ctx, client, c, params)
}

// renderAnthropicStep builds the Messages request for a step. It also returns
// the number of images rendered and their base64 bytes.
func renderAnthropicStep(c llm.Call) (anthropic.MessageNewParams, int, int, error) {
	messages, images, imageBytes, err := anthropicStepMessages(c)
	if err != nil {
		return anthropic.MessageNewParams{}, 0, 0, err
	}
	maxTokens, _ := anthropicStepMaxTokens(c)
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.Binding.Model),
		MaxTokens: maxTokens,
		System:    []anthropic.TextBlockParam{{Text: c.System}},
		Messages:  messages,
	}
	tools, err := anthropicStepTools(c.Tools)
	if err != nil {
		return anthropic.MessageNewParams{}, 0, 0, err
	}
	params.Tools = tools
	if c.CacheKey != "" {
		params.Metadata.UserID = anthropicparam.NewOpt(c.CacheKey)
	}
	if len(params.Tools) > 0 {
		// Parallel tool use is allowed; the kernel orders the calls (§4.5).
		if c.ToolChoiceNone {
			none := anthropic.NewToolChoiceNoneParam()
			params.ToolChoice.OfNone = &none
		} else {
			params.ToolChoice.OfAuto = &anthropic.ToolChoiceAutoParam{}
		}
	}
	switch c.Binding.ThinkingMode {
	case llm.ThinkingEnabled:
		adaptive := anthropic.NewThinkingConfigAdaptiveParam()
		params.Thinking.OfAdaptive = &adaptive
	case llm.ThinkingDisabled:
		disabled := anthropic.NewThinkingConfigDisabledParam()
		params.Thinking.OfDisabled = &disabled
	}
	cacheBreakpointsAnthropic(&params)
	return params, images, imageBytes, nil
}

// anthropicStepTools renders the tool list: the tools callable from the start
// (harness, core, carried) in order, with B1 on the last of them, then every
// surfaced tool with defer_loading in Surface order. A deferred tool is not
// part of the cached prefix; the surfacing tool_result's tool_reference block
// makes it callable from that point on, so a load never changes the bytes
// before it. A deferred tool never carries cache_control.
//
// Each tool is encoded with encoding/json from a map (sorted keys at every
// level) and sent verbatim: the SDK's schema param carries extra top-level
// schema keywords in a map it encodes in random order, which changed the
// tool bytes, and so the cached prefix, between identical requests.
func anthropicStepTools(tools []models.ModelStepTool) ([]anthropic.ToolUnionParam, error) {
	start := llm.StartTools(tools)
	out := make([]anthropic.ToolUnionParam, 0, len(tools))
	for i, tool := range start {
		raw, err := anthropicToolJSON(tool, false, i == len(start)-1)
		if err != nil {
			return nil, err
		}
		out = append(out, anthropicparam.Override[anthropic.ToolUnionParam](raw))
	}
	for _, tool := range tools {
		if tool.Surface == "" {
			continue
		}
		raw, err := anthropicToolJSON(tool, true, false)
		if err != nil {
			return nil, err
		}
		out = append(out, anthropicparam.Override[anthropic.ToolUnionParam](raw))
	}
	return out, nil
}

// anthropicToolJSON is one custom tool's request JSON, with deterministic
// bytes for the same tool.
func anthropicToolJSON(tool models.ModelStepTool, deferred, breakpoint bool) (json.RawMessage, error) {
	schema := tool.InputSchema
	if _, ok := schema["type"]; !ok {
		schema = make(map[string]interface{}, len(tool.InputSchema)+1)
		for key, value := range tool.InputSchema {
			schema[key] = value
		}
		schema["type"] = "object"
	}
	object := map[string]any{"name": tool.Name, "input_schema": schema}
	if tool.Description != "" {
		object["description"] = tool.Description
	}
	if deferred {
		object["defer_loading"] = true
	}
	if breakpoint {
		object["cache_control"] = map[string]string{"type": "ephemeral"}
	}
	raw, err := json.Marshal(object)
	if err != nil {
		return nil, modelstep.NewTurnHostFailure("invalid_model_step_request", "A tool's input schema cannot be encoded.", false)
	}
	return raw, nil
}

// anthropicStepMaxTokens is the call's required max_tokens and where it came
// from: the executor's cap, else the gateway allowance, else the catalog's
// model maximum. source is empty when the executor's cap applies; 0 means no
// limit is known, which OutputCap refuses before the call is sent.
func anthropicStepMaxTokens(c llm.Call) (int64, llm.OutputLimitSource) {
	if c.MaxTokens > 0 {
		return c.MaxTokens, ""
	}
	if allowance := c.Binding.OutputAllowance; allowance != nil {
		if allowance.Tokens > 0 {
			return allowance.Tokens, llm.OutputLimitProvider
		}
		if allowance.ModelLimits != nil && allowance.ModelLimits.MaxOutputTokens > 0 {
			return allowance.ModelLimits.MaxOutputTokens, llm.OutputLimitModelMaximum
		}
	}
	return 0, llm.OutputLimitNone
}

// anthropicOutputLimitUnknown fails a Messages step whose max_tokens cannot be
// known: the API requires one and no limit is guessed.
func anthropicOutputLimitUnknown(binding llm.Binding) error {
	model := strings.TrimSpace(binding.Model)
	where := "set the maximum output tokens on its Vault provider"
	if llm.UsesGateway(binding) {
		where = "add token limits to the gateway catalog"
	}
	return modelstep.NewTurnHostFailure(llm.FailureOutputLimitUnknown, "no output limit known for "+model+"; "+where, false)
}

// anthropicUserTurn collects consecutive user-role items into one user
// message. Tool results come first, then text and image blocks, as the
// Messages API requires.
type anthropicUserTurn struct {
	results []anthropic.ContentBlockParamUnion
	content []anthropic.ContentBlockParamUnion
}

func (t *anthropicUserTurn) empty() bool { return len(t.results) == 0 && len(t.content) == 0 }

func (t *anthropicUserTurn) text(text string) {
	if text != "" {
		t.content = append(t.content, anthropic.NewTextBlock(text))
	}
}

// anthropicStepMessages renders the entries as Messages API messages.
func anthropicStepMessages(c llm.Call) ([]anthropic.MessageParam, int, int, error) {
	var (
		messages   []anthropic.MessageParam
		user       anthropicUserTurn
		images     int
		imageBytes int
	)
	flush := func() {
		if user.empty() {
			return
		}
		blocks := append(append([]anthropic.ContentBlockParamUnion{}, user.results...), user.content...)
		messages = append(messages, anthropic.NewUserMessage(blocks...))
		user = anthropicUserTurn{}
	}
	// surfaced maps each declared surfaced tool to its surfacing entry; a
	// tool_reference to anything else would name an undeclared tool.
	surfaced := map[string]string{}
	for _, tool := range c.Tools {
		if tool.Surface != "" {
			surfaced[tool.Name] = tool.Surface
		}
	}
	image := func(part models.ContentPart) (*anthropic.ImageBlockParam, error) {
		if _, err := llm.ImageMedia(part); err != nil {
			return nil, err
		}
		images++
		imageBytes += len(part.DataBase64)
		return anthropic.NewImageBlockBase64(part.MediaType, part.DataBase64).OfImage, nil
	}
	for i := range c.Entries {
		entry := &c.Entries[i]
		switch entry.Type {
		case models.SessionEntryUser:
			if entry.User == nil {
				continue
			}
			user.text(llm.AuthorPrefix(entry.User.Author))
			for _, part := range entry.User.Content {
				if text, ok := llm.PartText(part); ok {
					user.text(text)
					continue
				}
				if c.OmitImages {
					user.text(llm.ImageOmittedText)
					continue
				}
				block, err := image(part)
				if err != nil {
					return nil, 0, 0, err
				}
				user.content = append(user.content, anthropic.ContentBlockParamUnion{OfImage: block})
			}
		case models.SessionEntryNote:
			user.text(llm.NoteText(entry.Note))
		case models.SessionEntryCompaction:
			user.text(llm.CompactionText(entry.Compaction))
		case models.SessionEntryTool:
			if entry.Tool == nil {
				continue
			}
			result := anthropic.ToolResultBlockParam{ToolUseID: anthropicToolUseID(entry.Tool.CallID)}
			if llm.ToolResultIsError(entry.Tool) {
				result.IsError = anthropicparam.NewOpt(true)
			}
			// A result that surfaces tools may hold only tool_reference
			// blocks: the Messages API rejects them beside text or images
			// ("Tool definitions ... cannot be mixed with other content").
			// That result's text and images follow as the user's content.
			surfaces := len(entry.Surfaces) > 0
			text := llm.ToolEntryText(c, entry)
			switch {
			case text == "":
			case surfaces:
				user.text(fmt.Sprintf("Result of %s (%s):\n%s", entry.Tool.Name, entry.Tool.CallID, text))
			default:
				result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{OfText: &anthropic.TextBlockParam{Text: text}})
			}
			if !c.OmitImages {
				for _, part := range entry.Tool.Result.Content {
					if part.Type != models.ContentPartImage {
						continue
					}
					block, err := image(part)
					if err != nil {
						return nil, 0, 0, err
					}
					if surfaces {
						user.content = append(user.content, anthropic.ContentBlockParamUnion{OfImage: block})
						continue
					}
					result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{OfImage: block})
				}
			}
			// The tools this load surfaced become callable here: each is
			// declared with defer_loading and referenced from this result.
			for _, name := range entry.Surfaces {
				if surfaced[name] != entry.ID {
					return nil, 0, 0, modelstep.NewTurnHostFailure("invalid_model_step_request",
						fmt.Sprintf("Tool entry %s references tool %q, which the step does not declare as surfaced there.", entry.ID, name), false)
				}
				result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{OfToolReference: &anthropic.ToolReferenceBlockParam{ToolName: name}})
			}
			user.results = append(user.results, anthropic.ContentBlockParamUnion{OfToolResult: &result})
		case models.SessionEntryAssistant:
			if entry.Assistant == nil {
				continue
			}
			flush()
			blocks, err := anthropicAssistantBlocks(entry, c.Cutoff)
			if err != nil {
				return nil, 0, 0, err
			}
			if len(blocks) > 0 {
				messages = append(messages, anthropic.NewAssistantMessage(blocks...))
			}
		case models.SessionEntryModelChange:
		}
	}
	user.text(c.SummaryText)
	flush()
	return messages, images, imageBytes, nil
}

// anthropicAssistantBlocks renders one assistant entry. An Anthropic entry
// replays its native blocks in order, verbatim, with thinking dropped at or
// before the cutoff; any other entry gets the neutral render.
func anthropicAssistantBlocks(entry *models.SessionEntryView, cutoff int64) ([]anthropic.ContentBlockParamUnion, error) {
	assistant := entry.Assistant
	if llm.SameProvider(assistant.Provider, models.ModelStepProviderAnthropic) && assistant.Native != nil && len(assistant.Native.Anthropic) > 0 {
		raw := anthropicReplayBlocks(assistant.Native, llm.ReplaysReasoning(entry, models.ModelStepProviderAnthropic, cutoff))
		blocks := make([]anthropic.ContentBlockParamUnion, 0, len(raw))
		for _, block := range raw {
			var union anthropic.ContentBlockUnion
			if err := union.UnmarshalJSON(block); err != nil {
				return nil, modelstep.NewTurnHostFailure("invalid_model_step_request", "An Anthropic assistant entry has an unreadable content block.", false)
			}
			if union.AsAny() == nil || union.Type == "text" && union.Text == "" {
				// A block type this SDK does not know cannot be replayed, and
				// the Messages API rejects empty text blocks.
				continue
			}
			blocks = append(blocks, union.ToParam())
		}
		return blocks, nil
	}
	var blocks []anthropic.ContentBlockParamUnion
	if assistant.Text != "" {
		blocks = append(blocks, anthropic.NewTextBlock(assistant.Text))
	}
	for _, call := range assistant.ToolCalls {
		arguments := call.Arguments
		if len(arguments) == 0 {
			arguments = json.RawMessage("{}")
		}
		blocks = append(blocks, anthropic.ContentBlockParamUnion{OfToolUse: &anthropic.ToolUseBlockParam{ID: anthropicToolUseID(call.ID), Name: call.Name, Input: arguments}})
	}
	return blocks, nil
}

// anthropicToolUseIDPattern is the id format the Messages API accepts for a
// tool_use block and the tool_result that answers it.
var anthropicToolUseIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// anthropicToolUseID is a tool call id in the form the Messages API accepts.
// A call another provider made may carry an id outside that form (some
// OpenAI-compatible providers use "functions.name:0"). An id that already
// fits, which every Anthropic id does, is sent unchanged, so native replay
// keeps its ids; any other id maps to one derived from it, the same for the
// tool_use and its tool_result on every step.
func anthropicToolUseID(id string) string {
	if anthropicToolUseIDPattern.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "call_" + hex.EncodeToString(sum[:12])
}

// cacheBreakpointsAnthropic places the message-side ephemeral cache
// breakpoints (§7.1); B1, on the last tool callable from the start, is set by
// anthropicStepTools. B2 goes on the system block, B3 on the last cacheable
// block of the last message, and B4 on the last cacheable block of the
// message before the last assistant message (the previous request's tail).
// Thinking blocks never carry one.
func cacheBreakpointsAnthropic(params *anthropic.MessageNewParams) {
	if len(params.System) > 0 {
		params.System[len(params.System)-1].CacheControl = anthropic.NewCacheControlEphemeralParam()
	}
	last := len(params.Messages) - 1
	if last < 0 {
		return
	}
	b3 := anthropicMarkLastCacheable(&params.Messages[last], nil)
	lastAssistant := -1
	for i := last; i >= 0; i-- {
		if params.Messages[i].Role == anthropic.MessageParamRoleAssistant {
			lastAssistant = i
			break
		}
	}
	if lastAssistant >= 1 {
		anthropicMarkLastCacheable(&params.Messages[lastAssistant-1], b3)
	}
}

// anthropicMarkLastCacheable sets a breakpoint on the message's last text,
// image, tool_use or tool_result block, unless that block's breakpoint is
// skip. It returns the marked breakpoint, or nil.
func anthropicMarkLastCacheable(message *anthropic.MessageParam, skip *anthropic.CacheControlEphemeralParam) *anthropic.CacheControlEphemeralParam {
	for i := len(message.Content) - 1; i >= 0; i-- {
		block := message.Content[i]
		if block.OfText == nil && block.OfImage == nil && block.OfToolUse == nil && block.OfToolResult == nil {
			continue
		}
		control := block.GetCacheControl()
		if control == nil || control == skip {
			return nil
		}
		*control = anthropic.NewCacheControlEphemeralParam()
		return control
	}
	return nil
}

// streamAnthropicStep streams one Messages call and accumulates the step's
// assistant entry.
func streamAnthropicStep(ctx context.Context, client anthropic.Client, c llm.Call, params anthropic.MessageNewParams) (*llm.Outcome, error) {
	started := time.Now()
	var message anthropic.Message
	var timing llm.StreamTiming
	stream := client.Messages.NewStreaming(ctx, params)
	defer stream.Close()
	stopped := false
	// The gateway reports the call's cost on message_delta's usage, which
	// Accumulate does not carry over.
	cost := 0.0
	// Tool input that is not valid JSON cannot be re-marshalled by
	// Accumulate at content_block_stop; it is kept here and the block's
	// input becomes {}.
	invalidInput := map[int]json.RawMessage{}
	// The preview reads the text streamed so far; it is kept running here
	// so each delta costs only its own length.
	var streamed strings.Builder
	// Blocks stream one after another: the first closed have stopped, and a
	// tool_use block's input is final once its content_block_stop is in.
	closed := 0
	for stream.Next() {
		event := stream.Current()
		output, toolStart, toolStop := false, false, false
		switch typed := event.AsAny().(type) {
		case anthropic.ContentBlockStartEvent:
			toolStart = typed.ContentBlock.Type == "tool_use"
			if typed.ContentBlock.Type == "thinking" || typed.ContentBlock.Type == "redacted_thinking" {
				c.Previewer().Thinking(ctx)
			}
		case anthropic.ContentBlockDeltaEvent:
			switch delta := typed.Delta.AsAny().(type) {
			case anthropic.ThinkingDelta:
				c.Previewer().Thinking(ctx)
			case anthropic.TextDelta:
				output = delta.Text != ""
				streamed.WriteString(delta.Text)
			case anthropic.InputJSONDelta:
				output = delta.PartialJSON != ""
			}
		case anthropic.ContentBlockStopEvent:
			if index := len(message.Content) - 1; index >= 0 {
				block := &message.Content[index]
				if block.Type == "tool_use" && !json.Valid(block.Input) {
					invalidInput[index] = append(json.RawMessage(nil), block.Input...)
					block.Input = json.RawMessage("{}")
				}
				toolStop = block.Type == "tool_use"
				closed = len(message.Content)
			}
		case anthropic.MessageDeltaEvent:
			if reported := llm.GatewayCost(typed.Usage.JSON.ExtraFields["cost"].Raw()); reported > 0 {
				cost = reported
			}
		case anthropic.MessageStopEvent:
			stopped = true
		}
		llm.ObserveTiming(ctx, &timing, time.Since(started), output)
		if err := message.Accumulate(event); err != nil {
			return nil, modelstep.NewTurnHostFailure("provider_response_failed", "The model provider ended the response with an error.", true)
		}
		if output || toolStart || toolStop {
			if err := anthropicStepPreview(ctx, c.Preview, message, streamed.String(), closed, invalidInput); err != nil {
				return nil, err
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, llm.ProviderError(ctx, c.Binding, "messages", err, anthropicAPIError(err), c.Tools)
	}
	if !stopped || message.StopReason == "" {
		return nil, llm.StreamIncompleteFailure()
	}
	duration := time.Since(started).Milliseconds()
	outcome, err := anthropicStepOutcome(ctx, c.Binding, message, invalidInput)
	if err != nil {
		return nil, err
	}
	outcome.Timing = timing
	outcome.Usage.Cost = cost
	llm.UsageFromTiming(&outcome.Usage, timing, duration)
	outcome.Assistant.Usage = outcome.Usage
	llm.TracePhase(ctx, "model.token_usage", "input_tokens", outcome.Usage.InputTokens, "output_tokens", outcome.Usage.OutputTokens,
		"cache_read_input_tokens", outcome.Usage.CacheReadTokens, "cache_write_input_tokens", outcome.Usage.CacheWriteTokens)
	return outcome, nil
}

// anthropicStepPreview feeds the step's answer preview from the message so
// far: the tool calls once one has started, otherwise the text streamed so
// far. A call of the first closed blocks is Complete unless its input was
// not JSON (its {} stands in for it).
func anthropicStepPreview(ctx context.Context, preview llm.Preview, message anthropic.Message, text string, closed int, invalidInput map[int]json.RawMessage) error {
	if preview == nil {
		return nil
	}
	var calls []models.ModelToolCall
	for index, block := range message.Content {
		if block.Type == "tool_use" {
			_, invalid := invalidInput[index]
			calls = append(calls, models.ModelToolCall{ID: block.ID, Name: block.Name, Arguments: json.RawMessage(block.Input),
				Complete: index < closed && !invalid})
		}
	}
	if len(calls) > 0 {
		return preview.ToolCalls(ctx, calls)
	}
	return preview.Text(ctx, text)
}

// anthropicStepOutcome turns a completed message into the step's outcome.
func anthropicStepOutcome(ctx context.Context, binding llm.Binding, message anthropic.Message, invalidInput map[int]json.RawMessage) (*llm.Outcome, error) {
	outcome := &llm.Outcome{}
	native := make([]json.RawMessage, 0, len(message.Content))
	var narration strings.Builder
	seenToolUse := false
	for index, block := range message.Content {
		if block.Type == "text" && block.Text == "" {
			// The Messages API rejects empty text blocks on replay.
			continue
		}
		native = append(native, anthropicNativeBlock(block))
		switch typed := block.AsAny().(type) {
		case anthropic.TextBlock:
			if !seenToolUse {
				narration.WriteString(typed.Text)
			}
		case anthropic.ToolUseBlock:
			seenToolUse = true
			arguments := json.RawMessage(typed.Input)
			if raw, ok := invalidInput[index]; ok {
				arguments = raw
			}
			outcome.Assistant.ToolCalls = append(outcome.Assistant.ToolCalls, models.ModelToolCall{ID: typed.ID, Name: typed.Name, Arguments: arguments})
		}
	}
	text := strings.TrimSpace(anthropicMessageText(message))
	calls := len(outcome.Assistant.ToolCalls)
	switch message.StopReason {
	case anthropic.StopReasonMaxTokens:
		outcome.Truncated = true
		outcome.Assistant.StopReason = models.ModelStopMaxTokens
	case anthropic.StopReasonRefusal:
		outcome.Assistant.StopReason = models.ModelStopRefusal
	default:
		// tool_use, end_turn, stop_sequence and pause_turn: what the message
		// holds decides.
		if calls > 0 {
			outcome.Assistant.StopReason = models.ModelStopToolCalls
		} else {
			outcome.Assistant.StopReason = models.ModelStopEnd
		}
	}
	// The entry records the binding's model, not the id the provider
	// reports: an alias binding (claude-x) is answered by a dated id
	// (claude-x-20250101), and reasoning replay compares the entry's model
	// with the binding's.
	outcome.Reported = strings.TrimSpace(string(message.Model))
	if reported := outcome.Reported; reported != "" && !strings.EqualFold(reported, binding.Model) {
		llm.TracePhase(ctx, "model.reported_model", "binding_model", binding.Model, "reported_model", reported)
	}
	outcome.Assistant.Provider = models.ModelStepProviderAnthropic
	outcome.Assistant.Model = binding.Model
	outcome.Assistant.Gateway = llm.UsesGateway(binding)
	outcome.Assistant.Text = text
	if len(native) > 0 {
		outcome.Assistant.Native = &models.AssistantNative{Anthropic: native}
	}
	if calls > 0 {
		outcome.Narration = strings.TrimSpace(narration.String())
	}
	// Anthropic reports cached prompt tokens outside input_tokens. Budgets
	// count every prompt token; the cache split is recorded separately.
	outcome.Usage = models.ModelStepUsage{
		InputTokens:      message.Usage.InputTokens + message.Usage.CacheCreationInputTokens + message.Usage.CacheReadInputTokens,
		OutputTokens:     message.Usage.OutputTokens,
		CacheReadTokens:  message.Usage.CacheReadInputTokens,
		CacheWriteTokens: message.Usage.CacheCreationInputTokens,
	}
	return outcome, nil
}

// anthropicNativeBlock is the stored form of one content block: the block as
// a request param, which is exactly what a replay sends back (thinking and
// signature strings unchanged). The SDK's RawJSON after content_block_stop is
// the whole re-marshalled union, with empty fields of every other block type,
// so it is not stored. A block type the SDK cannot convert keeps its RawJSON.
func anthropicNativeBlock(block anthropic.ContentBlockUnion) json.RawMessage {
	if block.AsAny() != nil {
		if encoded, err := json.Marshal(block.ToParam()); err == nil {
			return encoded
		}
	}
	return json.RawMessage(block.RawJSON())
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
