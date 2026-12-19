package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/google/uuid"
	"github.com/openai/openai-go"
	openaioption "github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/shared"
)

// Chat calls an OpenAI-compatible Chat Completions API (DeepSeek,
// Groq, Mistral, gateway chat, ...) for one model step (section 06 §7.3).
type Chat struct{}

var _ llm.StepProvider = Chat{}

func (Chat) API() models.ModelStepProvider { return models.ModelStepProviderChat }

// Replay: chat reasoning belongs to the current exchange only.
func (Chat) Replay() llm.ReplayRules { return llm.ReplayRules{CurrentExchangeOnly: true} }

// OutputCap keeps the shared cap; 0 leaves the call to the provider default.
func (Chat) OutputCap(llm.Call) (int64, llm.OutputLimitSource, error) { return 0, "", nil }

// chatReasoningFields are the non-standard delta fields compatible providers
// stream their reasoning in, in the order they are checked.
var chatReasoningFields = []string{"reasoning_content", "reasoning"}

// chatDefaultReasoningField is the field an entry's reasoning is replayed in
// when the entry does not name one.
const chatDefaultReasoningField = "reasoning_content"

func (Chat) Render(c llm.Call) (any, int, int, error) {
	params, images, imageBytes, err := renderChatStep(c)
	if err != nil {
		return nil, 0, 0, err
	}
	return params, images, imageBytes, nil
}

func (Chat) Call(ctx context.Context, c llm.Call) (*llm.Outcome, error) {
	params, _, _, err := renderChatStep(c)
	if err != nil {
		return nil, err
	}
	client, err := openAISDKClient(c.Client, c.Binding, "/chat/completions")
	if err != nil {
		return nil, err
	}
	return streamChatStep(ctx, client, c, params, chatStepRequestOptions(c.Binding)...)
}

// chatStepRequestOptions sets the binding's thinking controls, which are not
// part of the SDK params.
func chatStepRequestOptions(binding llm.Binding) []openaioption.RequestOption {
	var options []openaioption.RequestOption
	if binding.ThinkingMode != llm.ThinkingDefault {
		options = append(options, openaioption.WithJSONSet("thinking", map[string]string{"type": string(binding.ThinkingMode)}))
	}
	if binding.ThinkingEffort != "" && binding.ThinkingEffort != "automatic" {
		options = append(options, openaioption.WithJSONSet("reasoning_effort", binding.ThinkingEffort))
	}
	return options
}

// renderChatStep builds the Chat Completions request for a step. It also
// returns the number of images rendered and their base64 bytes.
func renderChatStep(c llm.Call) (openai.ChatCompletionNewParams, int, int, error) {
	messages, images, imageBytes, err := chatStepMessages(c)
	if err != nil {
		return openai.ChatCompletionNewParams{}, 0, 0, err
	}
	params := openai.ChatCompletionNewParams{Model: shared.ChatModel(c.Binding.Model), Messages: messages}
	if c.CacheKey != "" {
		params.PromptCacheKey = param.NewOpt(c.CacheKey)
	}
	// Start tools, then surfaced tools in Surface order. On the gateway a
	// surfaced tool is deferred and referenced from its surfacing tool
	// message, so a load keeps the cached prefix; elsewhere it is appended
	// (grow-only) and a load ends the prefix at the tools (see
	// model_step_surface.go).
	ordered := llm.StartTools(c.Tools)
	for _, tool := range c.Tools {
		if tool.Surface != "" {
			ordered = append(ordered, tool)
		}
	}
	for _, tool := range ordered {
		definition := shared.FunctionDefinitionParam{Name: tool.Name, Parameters: shared.FunctionParameters(tool.InputSchema)}
		if tool.Description != "" {
			definition.Description = param.NewOpt(tool.Description)
		}
		chatTool := openai.ChatCompletionToolParam{Function: definition}
		if tool.Surface != "" && c.Binding.DeferredChatTools {
			chatTool.SetExtraFields(map[string]any{"defer_loading": true})
		}
		params.Tools = append(params.Tools, chatTool)
	}
	// parallel_tool_calls is left at the provider default (parallel); the
	// kernel orders the calls (§4.5), and compatible gateways vary in
	// support for the field.
	if c.ToolChoiceNone && len(params.Tools) > 0 {
		params.ToolChoice.OfAuto = param.NewOpt("none")
	}
	if c.MaxTokens > 0 {
		params.MaxTokens = param.NewOpt(c.MaxTokens)
	}
	params.StreamOptions.IncludeUsage = param.NewOpt(true)
	params.ServiceTier = openai.ChatCompletionNewParamsServiceTier(c.Binding.ServiceTier)
	return params, images, imageBytes, nil
}

// chatToolImages are the images of one tool result, sent after the
// assistant's tool messages because a tool message carries only text.
type chatToolImages struct {
	name  string
	parts []models.ContentPart
}

// chatStepMessages renders the entries as Chat Completions messages.
func chatStepMessages(c llm.Call) ([]openai.ChatCompletionMessageParamUnion, int, int, error) {
	messages := []openai.ChatCompletionMessageParamUnion{openai.SystemMessage(c.System)}
	// surfaced maps each surfaced tool to its surfacing entry; a
	// tool_reference to anything else would name an undeclared tool.
	surfaced := map[string]string{}
	for _, tool := range c.Tools {
		if tool.Surface != "" {
			surfaced[tool.Name] = tool.Surface
		}
	}
	var (
		images     int
		imageBytes int
		pending    []chatToolImages
	)
	imagePart := func(part models.ContentPart) (openai.ChatCompletionContentPartUnionParam, error) {
		detail, err := llm.ImageMedia(part)
		if err != nil {
			return openai.ChatCompletionContentPartUnionParam{}, err
		}
		images++
		imageBytes += len(part.DataBase64)
		return openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
			URL: "data:" + part.MediaType + ";base64," + part.DataBase64, Detail: detail,
		}), nil
	}
	// flushImages sends the images of the tool results just rendered as one
	// user message, right after the tool message group.
	flushImages := func() error {
		if len(pending) == 0 {
			return nil
		}
		var parts []openai.ChatCompletionContentPartUnionParam
		for _, group := range pending {
			parts = append(parts, openai.TextContentPart("Images from "+group.name+":"))
			for _, part := range group.parts {
				rendered, err := imagePart(part)
				if err != nil {
					return err
				}
				parts = append(parts, rendered)
			}
		}
		pending = nil
		messages = append(messages, openai.UserMessage(parts))
		return nil
	}
	for i := range c.Entries {
		entry := &c.Entries[i]
		if entry.Type != models.SessionEntryTool && entry.Type != models.SessionEntryModelChange {
			if err := flushImages(); err != nil {
				return nil, 0, 0, err
			}
		}
		switch entry.Type {
		case models.SessionEntryUser:
			if entry.User == nil {
				continue
			}
			message, err := chatUserMessage(entry.User, c.OmitImages, imagePart)
			if err != nil {
				return nil, 0, 0, err
			}
			messages = append(messages, message)
		case models.SessionEntryNote:
			if text := llm.NoteText(entry.Note); text != "" {
				messages = append(messages, openai.UserMessage(text))
			}
		case models.SessionEntryCompaction:
			if text := llm.CompactionText(entry.Compaction); text != "" {
				messages = append(messages, openai.UserMessage(text))
			}
		case models.SessionEntryTool:
			if entry.Tool == nil {
				continue
			}
			message, err := chatToolMessage(c, entry, surfaced)
			if err != nil {
				return nil, 0, 0, err
			}
			messages = append(messages, message)
			if c.OmitImages {
				continue
			}
			var parts []models.ContentPart
			for _, part := range entry.Tool.Result.Content {
				if part.Type == models.ContentPartImage {
					parts = append(parts, part)
				}
			}
			if len(parts) > 0 {
				pending = append(pending, chatToolImages{name: entry.Tool.Name, parts: parts})
			}
		case models.SessionEntryAssistant:
			if entry.Assistant == nil {
				continue
			}
			if message, ok := chatAssistantMessage(entry, c.Cutoff); ok {
				messages = append(messages, message)
			}
		case models.SessionEntryModelChange:
		}
	}
	if err := flushImages(); err != nil {
		return nil, 0, 0, err
	}
	if c.SummaryText != "" {
		messages = append(messages, openai.UserMessage(c.SummaryText))
	}
	return messages, images, imageBytes, nil
}

// chatToolMessage renders a tool entry. On the gateway (deferredChatTools) a
// result that surfaced tools also references each of them with a
// tool_reference part, which the SDK has no type for.
func chatToolMessage(c llm.Call, entry *models.SessionEntryView, surfaced map[string]string) (openai.ChatCompletionMessageParamUnion, error) {
	text := llm.ToolEntryText(c, entry)
	if !c.Binding.DeferredChatTools || len(entry.Surfaces) == 0 {
		return openai.ToolMessage(text, entry.Tool.CallID), nil
	}
	content := make([]map[string]string, 0, len(entry.Surfaces)+1)
	if text != "" {
		content = append(content, map[string]string{"type": "text", "text": text})
	}
	for _, name := range entry.Surfaces {
		if surfaced[name] != entry.ID {
			return openai.ChatCompletionMessageParamUnion{}, modelstep.NewTurnHostFailure("invalid_model_step_request",
				fmt.Sprintf("Tool entry %s references tool %q, which the step does not declare as surfaced there.", entry.ID, name), false)
		}
		content = append(content, map[string]string{"type": "tool_reference", "tool_name": name})
	}
	raw, err := json.Marshal(map[string]any{"role": "tool", "tool_call_id": entry.Tool.CallID, "content": content})
	if err != nil {
		return openai.ChatCompletionMessageParamUnion{}, err
	}
	return param.Override[openai.ChatCompletionMessageParamUnion](json.RawMessage(raw)), nil
}

// chatUserMessage renders a user entry: a plain string when it is only text,
// otherwise content parts with the images inline.
func chatUserMessage(user *models.UserEntryView, omitImages bool, imagePart func(models.ContentPart) (openai.ChatCompletionContentPartUnionParam, error)) (openai.ChatCompletionMessageParamUnion, error) {
	var texts []string
	hasImages := false
	if prefix := llm.AuthorPrefix(user.Author); prefix != "" {
		texts = append(texts, prefix)
	}
	for _, part := range user.Content {
		if text, ok := llm.PartText(part); ok {
			texts = append(texts, text)
		} else if omitImages {
			texts = append(texts, llm.ImageOmittedText)
		} else {
			hasImages = true
		}
	}
	if !hasImages {
		return openai.UserMessage(chatJoinUserText(texts)), nil
	}
	var parts []openai.ChatCompletionContentPartUnionParam
	if prefix := llm.AuthorPrefix(user.Author); prefix != "" {
		parts = append(parts, openai.TextContentPart(prefix))
	}
	for _, part := range user.Content {
		if text, ok := llm.PartText(part); ok {
			if text != "" {
				parts = append(parts, openai.TextContentPart(text))
			}
			continue
		}
		rendered, err := imagePart(part)
		if err != nil {
			return openai.ChatCompletionMessageParamUnion{}, err
		}
		parts = append(parts, rendered)
	}
	return openai.UserMessage(parts), nil
}

// chatJoinUserText joins a text-only user entry. The author prefix already
// ends in a newline; the other parts are separated by one.
func chatJoinUserText(texts []string) string {
	var out strings.Builder
	for i, text := range texts {
		if i > 0 && !strings.HasSuffix(texts[i-1], "\n") {
			out.WriteString("\n")
		}
		out.WriteString(text)
	}
	return out.String()
}

// chatAssistantMessage renders one assistant entry from its neutral Text and
// ToolCalls. The reasoning a compatible provider streamed is replayed in its
// own field when the entry is a Chat entry after the cutoff (§6); the SDK's
// ToParam drops that field, which is why the message is built here.
func chatAssistantMessage(entry *models.SessionEntryView, cutoff int64) (openai.ChatCompletionMessageParamUnion, bool) {
	assistant := entry.Assistant
	var message openai.ChatCompletionAssistantMessageParam
	if assistant.Text != "" {
		message.Content.OfString = param.NewOpt(assistant.Text)
	}
	replay := llm.ReplaysReasoning(entry, models.ModelStepProviderChat, cutoff)
	for _, call := range assistant.ToolCalls {
		arguments := string(call.Arguments)
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		toolCall := openai.ChatCompletionMessageToolCallParam{
			ID: call.ID, Function: openai.ChatCompletionMessageToolCallFunctionParam{Name: call.Name, Arguments: arguments},
		}
		if native := assistant.Native; replay && native != nil && len(native.ChatToolCallExtras[call.ID]) > 0 {
			toolCall.SetExtraFields(map[string]any{"extra_content": native.ChatToolCallExtras[call.ID]})
		}
		message.ToolCalls = append(message.ToolCalls, toolCall)
	}
	if assistant.Text == "" && len(message.ToolCalls) == 0 {
		return openai.ChatCompletionMessageParamUnion{}, false
	}
	if native := assistant.Native; native != nil && native.ChatReasoning != "" && replay {
		field := native.ChatReasoningField
		if field == "" {
			field = chatDefaultReasoningField
		}
		message.SetExtraFields(map[string]any{field: native.ChatReasoning})
	}
	return openai.ChatCompletionMessageParamUnion{OfAssistant: &message}, true
}

// chatDeltaReasoning reads the reasoning text of one streamed delta from the
// first non-standard reasoning field that carries any.
func chatDeltaReasoning(delta openai.ChatCompletionChunkChoiceDelta) (field, piece string) {
	for _, name := range chatReasoningFields {
		raw, ok := delta.JSON.ExtraFields[name]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal([]byte(raw.Raw()), &text) == nil && text != "" {
			return name, text
		}
	}
	return "", ""
}

// chatStreamCalls numbers a stream's tool calls before the SDK accumulator
// sees them. The accumulator joins every delta with the same index into one
// call, but Gemini's OpenAI layer streams each parallel call whole under the
// same index with its own id, so a delta whose id differs from the open call
// at its index starts a new call. It also keeps each call's extra_content
// (Gemini's thought signature), which the accumulator drops.
type chatStreamCalls struct {
	open   map[int64]int // provider index -> position of its open call
	ids    []string
	extras []json.RawMessage
}

func (s *chatStreamCalls) add(deltas []openai.ChatCompletionChunkChoiceDeltaToolCall) {
	for j := range deltas {
		delta := &deltas[j]
		position, ok := s.open[delta.Index]
		if !ok || (delta.ID != "" && s.ids[position] != "" && s.ids[position] != delta.ID) {
			if s.open == nil {
				s.open = map[int64]int{}
			}
			position = len(s.ids)
			s.ids = append(s.ids, "")
			s.extras = append(s.extras, nil)
			s.open[delta.Index] = position
		}
		if delta.ID != "" {
			s.ids[position] = delta.ID
		}
		if raw := delta.JSON.ExtraFields["extra_content"].Raw(); raw != "" && raw != "null" {
			s.extras[position] = json.RawMessage(raw)
		}
		delta.Index = int64(position)
	}
}

// byID returns the kept extra_content by call id; a call without an id has
// nothing to replay it against.
func (s *chatStreamCalls) byID() map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for i, extra := range s.extras {
		if extra == nil || s.ids[i] == "" {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[s.ids[i]] = extra
	}
	return out
}

// streamChatStep streams one Chat Completions call and accumulates the step's
// assistant entry.
func streamChatStep(ctx context.Context, client openai.Client, c llm.Call, params openai.ChatCompletionNewParams, options ...openaioption.RequestOption) (*llm.Outcome, error) {
	started := time.Now()
	var timing llm.StreamTiming
	stream := client.Chat.Completions.NewStreaming(ctx, params, options...)
	defer stream.Close()
	acc := openai.ChatCompletionAccumulator{}
	// The accumulator sums only the token totals. Keep the usage chunk itself
	// so cached-token details (prompt_tokens_details, DeepSeek's
	// prompt_cache_hit_tokens) and the gateway's cost survive.
	var usage *openai.CompletionUsage
	// The accumulator drops non-standard delta fields, so the reasoning a
	// compatible provider streams is captured here. The first field seen
	// names the step's reasoning field.
	var reasoning strings.Builder
	reasoningField := ""
	var calls chatStreamCalls
	for stream.Next() {
		chunk := stream.Current()
		if chunk.JSON.Usage.Valid() && (chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0) {
			usage = &chunk.Usage
		}
		output := false
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			output = output || choice.Delta.Content != ""
			calls.add(choice.Delta.ToolCalls)
			for _, call := range choice.Delta.ToolCalls {
				output = output || call.Function.Arguments != "" || call.Function.Name != ""
			}
			if field, piece := chatDeltaReasoning(choice.Delta); piece != "" {
				c.Previewer().Thinking(ctx)
				if reasoningField == "" {
					reasoningField = field
				}
				if field == reasoningField {
					reasoning.WriteString(piece)
				}
			}
		}
		llm.ObserveTiming(ctx, &timing, time.Since(started), output)
		if !acc.AddChunk(chunk) {
			return nil, modelstep.NewTurnHostFailure("provider_response_failed", "The model provider's response could not be read.", true)
		}
		if output && len(acc.Choices) > 0 {
			if err := chatStepPreview(ctx, c.Preview, acc.Choices[0].Message); err != nil {
				return nil, err
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, llm.ProviderError(ctx, c.Binding, "chat.completions", err, openAIAPIError(err), c.Tools)
	}
	completion := acc.ChatCompletion
	if usage != nil {
		completion.Usage = *usage
	}
	// A compatible provider can close an SSE response (even with [DONE])
	// without the choice's terminal finish_reason. The accumulator still
	// holds text then; accepting it would publish a partial answer or
	// incomplete tool arguments.
	if len(completion.Choices) == 0 || completion.Choices[0].FinishReason == "" {
		return nil, llm.StreamIncompleteFailure()
	}
	duration := time.Since(started).Milliseconds()
	native := &models.AssistantNative{}
	if reasoning.Len() > 0 {
		native.ChatReasoningField = reasoningField
		native.ChatReasoning = reasoning.String()
	}
	native.ChatToolCallExtras = calls.byID()
	outcome, err := chatStepOutcome(ctx, c.Binding, completion, native)
	if err != nil {
		return nil, err
	}
	outcome.Timing = timing
	llm.UsageFromTiming(&outcome.Usage, timing, duration)
	outcome.Assistant.Usage = outcome.Usage
	llm.TracePhase(ctx, "model.token_usage", "input_tokens", outcome.Usage.InputTokens, "output_tokens", outcome.Usage.OutputTokens,
		"reasoning_tokens", outcome.Usage.ReasoningTokens, "cache_read_input_tokens", outcome.Usage.CacheReadTokens)
	return outcome, nil
}

// chatStepPreview feeds the step's answer preview from the message so far:
// the tool calls once one has started, otherwise the text.
func chatStepPreview(ctx context.Context, preview llm.Preview, message openai.ChatCompletionMessage) error {
	if preview == nil {
		return nil
	}
	if len(message.ToolCalls) > 0 {
		calls := make([]models.ModelToolCall, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			calls = append(calls, models.ModelToolCall{ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)})
		}
		return preview.ToolCalls(ctx, calls)
	}
	return preview.Text(ctx, message.Content)
}

// leakedCallMarkup is DeepSeek's own tool-call markup (<｜DSML｜invoke …>,
// </｜｜DSML｜｜ calls>). DeepSeek sometimes streams it as reply text after
// the answer instead of as a tool call; nothing a person wrote uses it.
var leakedCallMarkup = regexp.MustCompile(`</?｜+DSML｜+`)

// withoutLeakedCallMarkup is content up to the first leaked call markup,
// trimmed. The markup only ever trails the answer, so everything from it
// on is the leak.
func withoutLeakedCallMarkup(content string) string {
	if loc := leakedCallMarkup.FindStringIndex(content); loc != nil {
		content = content[:loc[0]]
	}
	return strings.TrimSpace(content)
}

// chatStepOutcome turns a finished completion into the step's outcome. Only
// the first choice counts: a step asks for one.
func chatStepOutcome(ctx context.Context, binding llm.Binding, completion openai.ChatCompletion, native *models.AssistantNative) (*llm.Outcome, error) {
	choice := completion.Choices[0]
	message := choice.Message
	outcome := &llm.Outcome{}
	for _, call := range message.ToolCalls {
		id := call.ID
		if id == "" {
			// Some compatible providers stream calls without an id; the
			// kernel pairs every call with its result by id.
			id = "call_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		}
		arguments := call.Function.Arguments
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		outcome.Assistant.ToolCalls = append(outcome.Assistant.ToolCalls, models.ModelToolCall{ID: id, Name: call.Function.Name, Arguments: json.RawMessage(arguments)})
	}
	text := withoutLeakedCallMarkup(message.Content)
	calls := len(outcome.Assistant.ToolCalls)
	switch {
	case choice.FinishReason == "length":
		outcome.Truncated = true
		outcome.Assistant.StopReason = models.ModelStopMaxTokens
	case choice.FinishReason == "content_filter":
		outcome.Assistant.StopReason = models.ModelStopRefusal
	case calls == 0 && text == "" && strings.TrimSpace(message.Refusal) != "":
		outcome.Assistant.StopReason = models.ModelStopRefusal
		text = strings.TrimSpace(message.Refusal)
	case calls > 0:
		// finish_reason tool_calls, or a provider that reports stop with
		// tool calls: what the message holds decides.
		outcome.Assistant.StopReason = models.ModelStopToolCalls
	default:
		outcome.Assistant.StopReason = models.ModelStopEnd
	}
	// The entry records the binding's model; reasoning replay compares
	// against it (§3.3).
	outcome.Reported = strings.TrimSpace(completion.Model)
	if reported := outcome.Reported; reported != "" && !strings.EqualFold(reported, binding.Model) {
		llm.TracePhase(ctx, "model.reported_model", "binding_model", binding.Model, "reported_model", reported)
	}
	outcome.Assistant.Provider = models.ModelStepProviderChat
	outcome.Assistant.Model = binding.Model
	outcome.Assistant.Gateway = llm.UsesGateway(binding)
	outcome.Assistant.Text = text
	if native != nil && (native.ChatReasoning != "" || len(native.ChatToolCallExtras) > 0) {
		outcome.Assistant.Native = native
	}
	if calls > 0 {
		outcome.Narration = text
	}
	// Chat prompt_tokens already include cached reads. The gateway reports
	// prompt-cache writes (a translated Anthropic call) outside them, so
	// budgets add them to the input like the Messages adapter does.
	cacheWrite := int64(0)
	if llm.UsesGateway(binding) {
		cacheWrite = hostedChatGatewayCacheWriteTokens(completion.Usage)
	}
	outcome.Usage = models.ModelStepUsage{
		InputTokens:      completion.Usage.PromptTokens + cacheWrite,
		OutputTokens:     completion.Usage.CompletionTokens,
		ReasoningTokens:  completion.Usage.CompletionTokensDetails.ReasoningTokens,
		CacheReadTokens:  hostedChatCachedTokens(completion.Usage),
		CacheWriteTokens: cacheWrite,
		Cost:             llm.GatewayCost(completion.Usage.JSON.ExtraFields["cost"].Raw()),
	}
	return outcome, nil
}
