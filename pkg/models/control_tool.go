package models

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

const (
	MinimumAskUserOptions                = 2
	MaximumAskUserOptions                = 6
	MaximumAskUserOptionLabelBytes       = 80
	MaximumAskUserOptionDescriptionBytes = 240
)

type ControlToolName string

const (
	ControlToolRequestDecision ControlToolName = "agent_request_decision"
	// ControlToolFinish ends the Run with the reply it is called in once
	// that reply's other calls have all succeeded (control_finish.go).
	ControlToolFinish          ControlToolName = "finish"
	ControlToolReportProgress  ControlToolName = "turn_report_progress"
	ControlToolWait            ControlToolName = "wait"
	ControlToolAskUser         ControlToolName = "ask_user"
	ControlToolReact           ControlToolName = "react"
	ControlToolStartTask       ControlToolName = "conversation_start_task"
	ControlToolStartSubagents  ControlToolName = "start_subagents"
	ControlToolWaitSubagents   ControlToolName = "wait_subagents"
	ControlToolReadSubagent    ControlToolName = "read_subagent"
	ControlToolMessageSubagent ControlToolName = "message_subagent"
	ControlToolStopSubagents   ControlToolName = "stop_subagents"
	ControlToolRunOperation    ControlToolName = "run_operation"
	ControlToolDelegate        ControlToolName = "agent_delegate"
	ControlToolDelegateReply   ControlToolName = "agent_delegate_reply"
	// Kernel-only calls of the runbook StepProducer (§12); never offered.
	ControlToolRunbookFork     ControlToolName = "runbook_fork"
	ControlToolRunbookDelegate ControlToolName = "runbook_delegate"
)

// ControlJSONResult is a control tool result: one json part holding value,
// compact. value["status"] defaults to the result status.
func ControlJSONResult(status ToolResultStatus, value map[string]interface{}) *ToolResult {
	if value == nil {
		value = map[string]interface{}{}
	}
	if _, ok := value["status"]; !ok {
		value["status"] = string(status)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		encoded, _ = json.Marshal(map[string]interface{}{"status": string(ToolResultFailed), "error": "result_unencodable", "message": "The tool result could not be encoded."})
		status = ToolResultFailed
	}
	return &ToolResult{
		Status: status, IsError: status != ToolResultSucceeded,
		Content: []ContentPart{{Type: ContentPartJSON, Value: encoded}},
	}
}

// DecodeControlArguments decodes raw strictly: unknown fields are refused and
// raw must hold exactly one JSON value. Empty input decodes as {}.
func DecodeControlArguments(raw json.RawMessage, target interface{}) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("arguments must be one JSON object")
	}
	return nil
}

// DecodeControlInto is the decode of a handler whose arguments are T.
func DecodeControlInto[T any](raw json.RawMessage) (interface{}, error) {
	var value T
	if err := DecodeControlArguments(raw, &value); err != nil {
		return nil, err
	}
	return &value, nil
}
