package openai

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/llm"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

// Responses calls the OpenAI Responses API for one model step
// (section 06 §7.2).
type Responses struct{}

var _ llm.StepProvider = Responses{}

const (
	// stepGatewayReasoningTTL is how long reasoning stays replayable through
	// the gateway; the gateway keeps Responses provenance for 24 hours.
	stepGatewayReasoningTTL = 23 * time.Hour
	// stepGatewayEncryptedReasoningCap is the most encrypted reasoning items
	// the gateway accepts in one request.
	stepGatewayEncryptedReasoningCap = 128
)

func (Responses) API() models.ModelStepProvider { return models.ModelStepProviderResponses }

// Replay: the gateway keeps Responses provenance for a while and takes a
// bounded number of encrypted reasoning items. With store=false each
// reasoning item is sent back by the caller, and a step without its own
// renders neutrally (function calls without item ids), so older steps'
// reasoning may be left out.
func (Responses) Replay() llm.ReplayRules {
	return llm.ReplayRules{GatewayTTL: stepGatewayReasoningTTL, GatewayEncryptedCap: stepGatewayEncryptedReasoningCap, DropsOlderReasoning: true}
}

// OutputCap keeps the shared cap; 0 leaves the call to the provider default.
func (Responses) OutputCap(llm.Call) (int64, llm.OutputLimitSource, error) {
	return 0, "", nil
}

func (Responses) Render(c llm.Call) (any, int, int, error) {
	params, images, imageBytes, err := renderResponsesStep(c)
	if err != nil {
		return nil, 0, 0, err
	}
	return params, images, imageBytes, nil
}

func (Responses) Call(ctx context.Context, c llm.Call) (*llm.Outcome, error) {
	params, _, _, err := renderResponsesStep(c)
	if err != nil {
		return nil, err
	}
	client, err := openAISDKClient(c.Client, c.Binding, "/responses")
	if err != nil {
		return nil, err
	}
	stream := client.Responses.NewStreaming(ctx, params)
	return streamResponsesStep(ctx, stream, c)
}

// renderResponsesStep builds the Responses request for a step. It also
// returns the number of images rendered and their base64 bytes.
func renderResponsesStep(c llm.Call) (responses.ResponseNewParams, int, int, error) {
	input, images, imageBytes, err := responsesStepInput(c)
	if err != nil {
		return responses.ResponseNewParams{}, 0, 0, err
	}
	params := responses.ResponseNewParams{
		Model:        shared.ResponsesModel(c.Binding.Model),
		Instructions: param.NewOpt(c.System),
		// The complete history is sent on every step; the gateway inspects
		// it, so no previous_response_id and nothing stored server-side.
		Store:   param.NewOpt(false),
		Include: []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
	}
	params.Input.OfInputItemList = input
	if c.CacheKey != "" {
		params.PromptCacheKey = param.NewOpt(c.CacheKey)
	}
	if c.MaxTokens > 0 {
		params.MaxOutputTokens = param.NewOpt(c.MaxTokens)
	}
	// With tool additions, surfaced tools are declared where they surface
	// (responsesStepInput); otherwise the list grows at its end, which
	// changes the bytes ahead of the instructions and input, so the cached
	// prefix ends at the tools (see model_step_surface.go).
	tools := c.Tools
	if c.Binding.ToolAdditions {
		tools = llm.StartTools(tools)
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
	if len(params.Tools) > 0 && c.ToolChoiceNone {
		params.ToolChoice.OfToolChoiceMode = param.NewOpt(responses.ToolChoiceOptionsNone)
	}
	switch c.Binding.ThinkingMode {
	case llm.ThinkingEnabled:
		params.Reasoning.Effort = shared.ReasoningEffortMedium
	case llm.ThinkingDisabled:
		params.Reasoning.Effort = shared.ReasoningEffort("none")
	}
	if c.Binding.ThinkingEffort != "" && c.Binding.ThinkingEffort != "automatic" {
		params.Reasoning.Effort = shared.ReasoningEffort(c.Binding.ThinkingEffort)
	}
	params.ServiceTier = responses.ResponseNewParamsServiceTier(c.Binding.ServiceTier)
	return params, images, imageBytes, nil
}

// responsesStepInput renders the entries as Responses input items.
func responsesStepInput(c llm.Call) (responses.ResponseInputParam, int, int, error) {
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
		detail, err := llm.ImageMedia(part)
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
	if c.Binding.ToolAdditions {
		surfaced = llm.SurfacedBy(c.Tools)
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
	for i := range c.Entries {
		entry := &c.Entries[i]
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
			if prefix := llm.AuthorPrefix(entry.User.Author); prefix != "" {
				parts = append(parts, responses.ResponseInputContentParamOfInputText(prefix))
			}
			for _, part := range entry.User.Content {
				if text, ok := llm.PartText(part); ok {
					if text != "" {
						parts = append(parts, responses.ResponseInputContentParamOfInputText(text))
					}
					continue
				}
				if c.OmitImages {
					parts = append(parts, responses.ResponseInputContentParamOfInputText(llm.ImageOmittedText))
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
			userText(llm.NoteText(entry.Note))
		case models.SessionEntryCompaction:
			userText(llm.CompactionText(entry.Compaction))
		case models.SessionEntryTool:
			if entry.Tool == nil {
				continue
			}
			text := llm.ToolEntryText(c, entry)
			items = append(items, responses.ResponseInputItemParamOfFunctionCallOutput(entry.Tool.CallID, text))
			additions = append(additions, surfaced[entry.ID]...)
			if c.OmitImages {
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
			items = append(items, responsesAssistantItems(entry, c.Cutoff)...)
		case models.SessionEntryModelChange:
		}
	}
	if err := flushToolImages(); err != nil {
		return nil, 0, 0, err
	}
	userText(c.SummaryText)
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
func responsesAssistantItems(entry *models.SessionEntryView, cutoff int64) []responses.ResponseInputItemUnionParam {
	assistant := entry.Assistant
	if llm.ReplaysReasoning(entry, models.ModelStepProviderResponses, cutoff) && assistant.Native != nil && len(assistant.Native.Responses) > 0 {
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
func streamResponsesStep(ctx context.Context, stream responsesEventStream, c llm.Call) (*llm.Outcome, error) {
	defer stream.Close()
	started := time.Now()
	var response responses.Response
	var timing llm.StreamTiming
	var streamed strings.Builder
	terminal := false
	// The preview sees the function calls as they stream: names from
	// output_item.added, arguments from the argument deltas, and the final
	// arguments, marked Complete, from function_call_arguments.done or
	// output_item.done, whichever comes first.
	var previewCalls []models.ModelToolCall
	previewCallIndex := map[int64]int{}
	for stream.Next() {
		event := stream.Current()
		output := false
		var previewErr error
		switch typed := event.AsAny().(type) {
		case responses.ResponseOutputItemAddedEvent:
			if typed.Item.Type == "reasoning" {
				c.Previewer().Thinking(ctx)
			}
			if typed.Item.Type == "function_call" {
				previewCallIndex[typed.OutputIndex] = len(previewCalls)
				previewCalls = append(previewCalls, models.ModelToolCall{ID: typed.Item.CallID, Name: typed.Item.Name})
				previewErr = c.Previewer().ToolCalls(ctx, previewCalls)
			}
		case responses.ResponseReasoningSummaryTextDeltaEvent:
			c.Previewer().Thinking(ctx)
		case responses.ResponseTextDeltaEvent:
			output = typed.Delta != ""
			streamed.WriteString(typed.Delta)
			if len(previewCalls) == 0 && output {
				previewErr = c.Previewer().Text(ctx, streamed.String())
			}
		case responses.ResponseFunctionCallArgumentsDeltaEvent:
			output = typed.Delta != ""
			if index, ok := previewCallIndex[typed.OutputIndex]; ok && output {
				previewCalls[index].Arguments = append(previewCalls[index].Arguments, typed.Delta...)
				previewErr = c.Previewer().ToolCalls(ctx, previewCalls)
			}
		case responses.ResponseFunctionCallArgumentsDoneEvent:
			if index, ok := previewCallIndex[typed.OutputIndex]; ok && !previewCalls[index].Complete {
				previewCalls[index].Arguments, previewCalls[index].Complete = json.RawMessage(typed.Arguments), true
				previewErr = c.Previewer().ToolCalls(ctx, previewCalls)
			}
		case responses.ResponseOutputItemDoneEvent:
			if index, ok := previewCallIndex[typed.OutputIndex]; ok && typed.Item.Type == "function_call" && !previewCalls[index].Complete {
				previewCalls[index].Arguments, previewCalls[index].Complete = json.RawMessage(typed.Item.Arguments), true
				previewErr = c.Previewer().ToolCalls(ctx, previewCalls)
			}
		case responses.ResponseCompletedEvent:
			response = typed.Response
			terminal = true
		case responses.ResponseIncompleteEvent:
			response = typed.Response
			terminal = true
		case responses.ResponseFailedEvent:
			code := string(typed.Response.Error.Code)
			slog.WarnContext(ctx, "model step Responses stream failed", append(llm.StepIdentityFields(ctx), "model", c.Binding.Model, "code", code,
				"provider_message", llm.ProviderMessage(c.Binding, typed.Response.Error.Message))...)
			return nil, hostedResponsesStreamFailure(code)
		case responses.ResponseErrorEvent:
			slog.WarnContext(ctx, "model step Responses stream error", append(llm.StepIdentityFields(ctx), "model", c.Binding.Model, "code", typed.Code,
				"provider_message", llm.ProviderMessage(c.Binding, typed.Message))...)
			return nil, hostedResponsesStreamFailure(typed.Code)
		}
		llm.ObserveTiming(ctx, &timing, time.Since(started), output)
		if previewErr != nil {
			return nil, previewErr
		}
	}
	if err := stream.Err(); err != nil {
		return nil, llm.ProviderError(ctx, c.Binding, "responses", err, openAIAPIError(err), c.Tools)
	}
	if !terminal {
		return nil, llm.StreamIncompleteFailure()
	}
	duration := time.Since(started).Milliseconds()
	outcome, err := responsesStepOutcome(ctx, c.Binding, response)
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

// responsesStepOutcome turns a terminal response into the step's outcome.
func responsesStepOutcome(ctx context.Context, binding llm.Binding, response responses.Response) (*llm.Outcome, error) {
	outcome := &llm.Outcome{}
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
			outcome.Assistant.ToolCalls = append(outcome.Assistant.ToolCalls,
				models.ModelToolCall{ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(item.Arguments)})
		}
	}
	text := strings.TrimSpace(response.OutputText())
	calls := len(outcome.Assistant.ToolCalls)
	incomplete := string(response.Status) == "incomplete"
	switch {
	case incomplete && response.IncompleteDetails.Reason == "content_filter", refused:
		outcome.Assistant.StopReason = models.ModelStopRefusal
	case incomplete:
		// max_output_tokens, or an incomplete response without a reason:
		// the output was cut off.
		outcome.Truncated = true
		outcome.Assistant.StopReason = models.ModelStopMaxTokens
	case calls > 0:
		outcome.Assistant.StopReason = models.ModelStopToolCalls
	default:
		outcome.Assistant.StopReason = models.ModelStopEnd
	}
	// The entry records the binding's model, so reasoning replay keeps
	// matching when the provider reports a dated id for an alias binding.
	outcome.Reported = strings.TrimSpace(string(response.Model))
	if reported := outcome.Reported; reported != "" && !strings.EqualFold(reported, binding.Model) {
		llm.TracePhase(ctx, "model.reported_model", "binding_model", binding.Model, "reported_model", reported)
	}
	outcome.Assistant.Provider = models.ModelStepProviderResponses
	outcome.Assistant.Model = binding.Model
	outcome.Assistant.Gateway = llm.UsesGateway(binding)
	outcome.Assistant.Text = text
	if len(native) > 0 {
		outcome.Assistant.Native = &models.AssistantNative{Responses: native}
	}
	if calls > 0 {
		outcome.Narration = strings.TrimSpace(narration.String())
	}
	// Responses input_tokens already include the cached prompt tokens.
	outcome.Usage = models.ModelStepUsage{
		InputTokens:     response.Usage.InputTokens,
		OutputTokens:    response.Usage.OutputTokens,
		ReasoningTokens: response.Usage.OutputTokensDetails.ReasoningTokens,
		CacheReadTokens: response.Usage.InputTokensDetails.CachedTokens,
		Cost:            llm.GatewayCost(response.Usage.JSON.ExtraFields["cost"].Raw()),
	}
	return outcome, nil
}

// hostedResponsesStreamFailure classifies a Responses stream that the
// provider accepted and then ended with response.failed or an error event.
// Codes that describe the request itself are deterministic rejections; any
// other failure, including one the gateway reports without a known code, is
// a provider-side failure the host retries.
func hostedResponsesStreamFailure(code string) error {
	normalized := strings.ToLower(strings.TrimSpace(code))
	switch {
	case normalized == "invalid_prompt", normalized == "modality_contract_violation", strings.HasPrefix(normalized, "invalid_"),
		strings.Contains(normalized, "image"), strings.Contains(normalized, "content_policy"), strings.Contains(normalized, "context_length"):
		return modelstep.NewTurnHostFailure("provider_request_rejected", "Model provider rejected the Responses request; verify model compatibility.", false)
	default:
		return modelstep.NewTurnHostFailure("provider_response_failed", "The model provider ended the response with an error.", true)
	}
}
