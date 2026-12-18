package llm

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

// responsesStepProvider calls the OpenAI Responses API for one model step
// (section 06 §7.2).
type responsesStepProvider struct{}

var _ stepProvider = responsesStepProvider{}

func (responsesStepProvider) render(c providerCall) (any, int, int, error) {
	params, images, imageBytes, err := renderResponsesStep(c)
	if err != nil {
		return nil, 0, 0, err
	}
	return params, images, imageBytes, nil
}

func (responsesStepProvider) call(ctx context.Context, c providerCall) (*providerOutcome, error) {
	params, _, _, err := renderResponsesStep(c)
	if err != nil {
		return nil, err
	}
	client, err := openAISDKClient(c.client, c.binding, "/responses")
	if err != nil {
		return nil, err
	}
	stream := client.Responses.NewStreaming(ctx, params)
	return streamResponsesStep(ctx, stream, c)
}

// renderResponsesStep builds the Responses request for a step. It also
// returns the number of images rendered and their base64 bytes.
func renderResponsesStep(c providerCall) (responses.ResponseNewParams, int, int, error) {
	input, images, imageBytes, err := responsesStepInput(c)
	if err != nil {
		return responses.ResponseNewParams{}, 0, 0, err
	}
	params := responses.ResponseNewParams{
		Model:        shared.ResponsesModel(c.binding.Model),
		Instructions: param.NewOpt(c.system),
		// The complete history is sent on every step; the gateway inspects
		// it, so no previous_response_id and nothing stored server-side.
		Store:   param.NewOpt(false),
		Include: []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
	}
	params.Input.OfInputItemList = input
	if c.cacheKey != "" {
		params.PromptCacheKey = param.NewOpt(c.cacheKey)
	}
	if c.maxTokens > 0 {
		params.MaxOutputTokens = param.NewOpt(c.maxTokens)
	}
	// With tool additions, surfaced tools are declared where they surface
	// (responsesStepInput); otherwise the list grows at its end, which
	// changes the bytes ahead of the instructions and input, so the cached
	// prefix ends at the tools (see model_step_surface.go).
	tools := c.tools
	if c.binding.ToolAdditions {
		tools = stepStartTools(tools)
	}
	for _, tool := range tools {
		function := responses.ToolParamOfFunction(tool.Name, tool.InputSchema, false)
		if tool.Description != "" {
			function.OfFunction.Description = param.NewOpt(tool.Description)
		}
		params.Tools = append(params.Tools, function)
	}
	// Parallel tool calls stay at the provider default; the kernel orders
	// the calls (§4.5).
	if len(params.Tools) > 0 && c.toolChoiceNone {
		params.ToolChoice.OfToolChoiceMode = param.NewOpt(responses.ToolChoiceOptionsNone)
	}
	switch c.binding.ThinkingMode {
	case ThinkingEnabled:
		params.Reasoning.Effort = shared.ReasoningEffortMedium
	case ThinkingDisabled:
		params.Reasoning.Effort = shared.ReasoningEffort("none")
	}
	if c.binding.ThinkingEffort != "" && c.binding.ThinkingEffort != "automatic" {
		params.Reasoning.Effort = shared.ReasoningEffort(c.binding.ThinkingEffort)
	}
	params.ServiceTier = responses.ResponseNewParamsServiceTier(c.binding.ServiceTier)
	return params, images, imageBytes, nil
}

// responsesStepInput renders the entries as Responses input items.
func responsesStepInput(c providerCall) (responses.ResponseInputParam, int, int, error) {
	current := stepBinding{provider: models.ModelStepProviderResponses}
	var (
		items      responses.ResponseInputParam
		images     int
		imageBytes int
		// toolImages are the images of the tool results since the last
		// assistant entry; function_call_output is text only, so they
		// follow the outputs as one user message.
		toolImages responses.ResponseInputMessageContentListParam
	)
	image := func(part models.ContentPart) (responses.ResponseInputContentUnionParam, error) {
		detail, err := stepImageMedia(part)
		if err != nil {
			return responses.ResponseInputContentUnionParam{}, err
		}
		images++
		imageBytes += len(part.DataBase64)
		block := responses.ResponseInputContentParamOfInputImage(responses.ResponseInputImageDetail(detail))
		block.OfInputImage.ImageURL = param.NewOpt("data:" + part.MediaType + ";base64," + part.DataBase64)
		return block, nil
	}
	userText := func(text string) {
		if text != "" {
			items = append(items, responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleUser))
		}
	}
	// additions are the tools the tool results since the last assistant
	// entry surfaced, declared after those results and their images.
	var surfaced map[string][]models.ModelStepTool
	if c.binding.ToolAdditions {
		surfaced = surfacedBy(c.tools)
	}
	var additions []models.ModelStepTool
	flushToolImages := func() error {
		if len(toolImages) > 0 {
			items = append(items, responses.ResponseInputItemParamOfMessage(toolImages, responses.EasyInputMessageRoleUser))
			toolImages = nil
		}
		if len(additions) > 0 {
			item, err := responsesAdditionalTools(additions)
			if err != nil {
				return err
			}
			items = append(items, item)
			additions = nil
		}
		return nil
	}
	for i := range c.entries {
		entry := &c.entries[i]
		if entry.Type != models.SessionEntryTool {
			if err := flushToolImages(); err != nil {
				return nil, 0, 0, err
			}
		}
		switch entry.Type {
		case models.SessionEntryUser:
			if entry.User == nil {
				continue
			}
			var parts responses.ResponseInputMessageContentListParam
			if prefix := stepAuthorPrefix(entry.User.Author); prefix != "" {
				parts = append(parts, responses.ResponseInputContentParamOfInputText(prefix))
			}
			for _, part := range entry.User.Content {
				if text, ok := stepPartText(part); ok {
					if text != "" {
						parts = append(parts, responses.ResponseInputContentParamOfInputText(text))
					}
					continue
				}
				if c.omitImages {
					parts = append(parts, responses.ResponseInputContentParamOfInputText(ImageOmittedText))
					continue
				}
				block, err := image(part)
				if err != nil {
					return nil, 0, 0, err
				}
				parts = append(parts, block)
			}
			if len(parts) > 0 {
				items = append(items, responses.ResponseInputItemParamOfMessage(parts, responses.EasyInputMessageRoleUser))
			}
		case models.SessionEntryNote:
			userText(stepNoteText(entry.Note))
		case models.SessionEntryCompaction:
			userText(stepCompactionText(entry.Compaction))
		case models.SessionEntryTool:
			if entry.Tool == nil {
				continue
			}
			text := stepToolEntryText(c, entry)
			items = append(items, responses.ResponseInputItemParamOfFunctionCallOutput(entry.Tool.CallID, text))
			additions = append(additions, surfaced[entry.ID]...)
			if c.omitImages {
				continue
			}
			first := true
			for _, part := range entry.Tool.Result.Content {
				if part.Type != models.ContentPartImage {
					continue
				}
				block, err := image(part)
				if err != nil {
					return nil, 0, 0, err
				}
				if first {
					toolImages = append(toolImages, responses.ResponseInputContentParamOfInputText("Images from "+entry.Tool.Name+":"))
					first = false
				}
				toolImages = append(toolImages, block)
			}
		case models.SessionEntryAssistant:
			if entry.Assistant == nil {
				continue
			}
			items = append(items, responsesAssistantItems(entry, current, c.cutoff)...)
		case models.SessionEntryModelChange:
		}
	}
	if err := flushToolImages(); err != nil {
		return nil, 0, 0, err
	}
	userText(c.summaryText)
	return items, images, imageBytes, nil
}

// responsesAdditionalTools is the additional_tools input item that declares
// surfaced function tools partway through the input, so the top-level tools
// and every earlier item keep their bytes. The SDK has no type for it; the
// item is encoded with encoding/json (sorted keys) and sent verbatim.
func responsesAdditionalTools(tools []models.ModelStepTool) (responses.ResponseInputItemUnionParam, error) {
	functions := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function := map[string]any{"type": "function", "name": tool.Name, "parameters": tool.InputSchema, "strict": false}
		if tool.Description != "" {
			function["description"] = tool.Description
		}
		functions = append(functions, function)
	}
	raw, err := json.Marshal(map[string]any{"type": "additional_tools", "role": "developer", "tools": functions})
	if err != nil {
		return responses.ResponseInputItemUnionParam{}, modelstep.NewTurnHostFailure("invalid_model_step_request", "A tool's input schema cannot be encoded.", false)
	}
	return param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(raw)), nil
}

// responsesAssistantItems renders one assistant entry. A Responses entry
// after the cutoff replays every stored output item verbatim (reasoning with
// its encrypted content, messages and function calls with their ids). Any
// other entry gets the neutral render: an assistant message with the text and
// one function_call per call, all without item ids, because the API rejects
// an fc_ id whose reasoning item is missing.
func responsesAssistantItems(entry *models.SessionEntryView, current stepBinding, cutoff int64) []responses.ResponseInputItemUnionParam {
	assistant := entry.Assistant
	if stepReplaysReasoning(entry, current, cutoff) && assistant.Native != nil && len(assistant.Native.Responses) > 0 {
		items := make([]responses.ResponseInputItemUnionParam, 0, len(assistant.Native.Responses))
		for _, raw := range assistant.Native.Responses {
			items = append(items, param.Override[responses.ResponseInputItemUnionParam](raw))
		}
		return items
	}
	var items []responses.ResponseInputItemUnionParam
	if assistant.Text != "" {
		items = append(items, responses.ResponseInputItemParamOfMessage(assistant.Text, responses.EasyInputMessageRoleAssistant))
	}
	for _, call := range assistant.ToolCalls {
		arguments := string(call.Arguments)
		if arguments == "" {
			arguments = "{}"
		}
		items = append(items, responses.ResponseInputItemParamOfFunctionCall(arguments, call.ID, call.Name))
	}
	return items
}

// responsesEventStream is the part of the SDK stream a step reads.
type responsesEventStream interface {
	Next() bool
	Current() responses.ResponseStreamEventUnion
	Err() error
	Close() error
}

// streamResponsesStep streams one Responses call and accumulates the step's
// assistant entry from the terminal response.
func streamResponsesStep(ctx context.Context, stream responsesEventStream, c providerCall) (*providerOutcome, error) {
	defer stream.Close()
	started := time.Now()
	var response responses.Response
	var timing hostedProviderStreamTiming
	var streamed strings.Builder
	terminal := false
	// The preview sees the function calls as they stream: names from
	// output_item.added, arguments from the argument deltas.
	var previewCalls []models.ModelToolCall
	previewCallIndex := map[int64]int{}
	for stream.Next() {
		event := stream.Current()
		output := false
		var previewErr error
		switch typed := event.AsAny().(type) {
		case responses.ResponseOutputItemAddedEvent:
			if typed.Item.Type == "reasoning" {
				c.previewer().Thinking(ctx)
			}
			if typed.Item.Type == "function_call" {
				previewCallIndex[typed.OutputIndex] = len(previewCalls)
				previewCalls = append(previewCalls, models.ModelToolCall{ID: typed.Item.CallID, Name: typed.Item.Name})
				previewErr = c.previewer().ToolCalls(ctx, previewCalls)
			}
		case responses.ResponseReasoningSummaryTextDeltaEvent:
			c.previewer().Thinking(ctx)
		case responses.ResponseTextDeltaEvent:
			output = typed.Delta != ""
			streamed.WriteString(typed.Delta)
			if len(previewCalls) == 0 && output {
				previewErr = c.previewer().Text(ctx, streamed.String())
			}
		case responses.ResponseFunctionCallArgumentsDeltaEvent:
			output = typed.Delta != ""
			if index, ok := previewCallIndex[typed.OutputIndex]; ok && output {
				previewCalls[index].Arguments = append(previewCalls[index].Arguments, typed.Delta...)
				previewErr = c.previewer().ToolCalls(ctx, previewCalls)
			}
		case responses.ResponseCompletedEvent:
			response = typed.Response
			terminal = true
		case responses.ResponseIncompleteEvent:
			response = typed.Response
			terminal = true
		case responses.ResponseFailedEvent:
			code := string(typed.Response.Error.Code)
			slog.WarnContext(ctx, "model step Responses stream failed", append(hostedTurnIdentityFields(ctx), "model", c.binding.Model, "code", code,
				"provider_message", hostedProviderMessage(c.binding, typed.Response.Error.Message))...)
			return nil, hostedResponsesStreamFailure(code)
		case responses.ResponseErrorEvent:
			slog.WarnContext(ctx, "model step Responses stream error", append(hostedTurnIdentityFields(ctx), "model", c.binding.Model, "code", typed.Code,
				"provider_message", hostedProviderMessage(c.binding, typed.Message))...)
			return nil, hostedResponsesStreamFailure(typed.Code)
		}
		observeHostedProviderTiming(ctx, &timing, time.Since(started), output)
		if previewErr != nil {
			return nil, previewErr
		}
	}
	if err := stream.Err(); err != nil {
		return nil, stepProviderError(ctx, c.binding, "responses", err, c.tools)
	}
	if !terminal {
		return nil, stepStreamIncompleteFailure()
	}
	duration := time.Since(started).Milliseconds()
	outcome, err := responsesStepOutcome(ctx, c.binding, response)
	if err != nil {
		return nil, err
	}
	outcome.timing = timing
	stepUsageFromTiming(&outcome.usage, timing, duration)
	outcome.assistant.Usage = outcome.usage
	TracePhase(ctx, "model.token_usage", "input_tokens", outcome.usage.InputTokens, "output_tokens", outcome.usage.OutputTokens,
		"reasoning_tokens", outcome.usage.ReasoningTokens, "cache_read_input_tokens", outcome.usage.CacheReadTokens)
	return outcome, nil
}

// responsesStepOutcome turns a terminal response into the step's outcome.
func responsesStepOutcome(ctx context.Context, binding Binding, response responses.Response) (*providerOutcome, error) {
	outcome := &providerOutcome{}
	native := make([]json.RawMessage, 0, len(response.Output))
	var narration strings.Builder
	seenCall, refused := false, false
	for _, item := range response.Output {
		if raw := item.RawJSON(); raw != "" {
			native = append(native, json.RawMessage(raw))
		} else if encoded, err := json.Marshal(item); err == nil {
			native = append(native, encoded)
		}
		switch item.Type {
		case "message":
			for _, content := range item.Content {
				switch content.Type {
				case "output_text":
					if !seenCall {
						narration.WriteString(content.Text)
					}
				case "refusal":
					refused = true
				}
			}
		case "function_call":
			seenCall = true
			outcome.assistant.ToolCalls = append(outcome.assistant.ToolCalls,
				models.ModelToolCall{ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(item.Arguments)})
		}
	}
	text := strings.TrimSpace(response.OutputText())
	calls := len(outcome.assistant.ToolCalls)
	incomplete := string(response.Status) == "incomplete"
	switch {
	case incomplete && response.IncompleteDetails.Reason == "content_filter", refused:
		outcome.assistant.StopReason = models.ModelStopRefusal
	case incomplete:
		// max_output_tokens, or an incomplete response without a reason:
		// the output was cut off.
		outcome.truncated = true
		outcome.assistant.StopReason = models.ModelStopMaxTokens
	case calls > 0:
		outcome.assistant.StopReason = models.ModelStopToolCalls
	default:
		outcome.assistant.StopReason = models.ModelStopEnd
	}
	// The entry records the binding's model, so reasoning replay keeps
	// matching when the provider reports a dated id for an alias binding.
	outcome.reported = strings.TrimSpace(string(response.Model))
	if reported := outcome.reported; reported != "" && !strings.EqualFold(reported, binding.Model) {
		TracePhase(ctx, "model.reported_model", "binding_model", binding.Model, "reported_model", reported)
	}
	outcome.assistant.Provider = models.ModelStepProviderResponses
	outcome.assistant.Model = binding.Model
	outcome.assistant.Gateway = stepBindingUsesGateway(binding)
	outcome.assistant.Text = text
	if len(native) > 0 {
		outcome.assistant.Native = &models.AssistantNative{Responses: native}
	}
	if calls > 0 {
		outcome.narration = strings.TrimSpace(narration.String())
	}
	// Responses input_tokens already include the cached prompt tokens.
	outcome.usage = models.ModelStepUsage{
		InputTokens:     response.Usage.InputTokens,
		OutputTokens:    response.Usage.OutputTokens,
		ReasoningTokens: response.Usage.OutputTokensDetails.ReasoningTokens,
		CacheReadTokens: response.Usage.InputTokensDetails.CachedTokens,
		Cost:            hostedGatewayCost(response.Usage.JSON.ExtraFields["cost"].Raw()),
	}
	return outcome, nil
}
