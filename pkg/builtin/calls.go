package builtin

import "github.com/axiom-studio/openseal/pkg/skill"

// Call sessions: calls with this Agent and meetings it joined. A session's
// kind ("call" or "meeting"), title and platform say which; the tools treat
// both the same.

const (
	ListCallSessions   = "list_call_sessions"
	ReadCallTranscript = "read_call_transcript"
	// MaximumCallSessionsPage and MaximumCallTranscriptPage bound one page.
	MaximumCallSessionsPage   = 20
	MaximumCallTranscriptPage = 20
)

func callSessionSchema() map[string]interface{} {
	text := map[string]interface{}{"type": "string"}
	return object([]interface{}{"id", "conversationId", "kind", "status", "startedAt"}, map[string]interface{}{
		"id": text, "conversationId": text, "kind": map[string]interface{}{"type": "string", "enum": []interface{}{"call", "meeting"}},
		"title": text, "platform": text, "status": map[string]interface{}{"type": "string", "enum": []interface{}{"active", "ended"}},
		"startedAt": text, "endedAt": text,
		"summary": object([]interface{}{"turns", "replies", "durationSeconds"}, map[string]interface{}{
			"turns": map[string]interface{}{"type": "integer"}, "replies": map[string]interface{}{"type": "integer"},
			"durationSeconds": map[string]interface{}{"type": "integer"}, "outcome": text,
		}),
	})
}

func ListCallSessionsAction() skill.Action {
	return skill.Action{
		Name: ListCallSessions,
		Description: "List call sessions newest first: calls in this chat and meetings joined from it, or with everyChat every call and meeting the person you act for had with you. " +
			"Each has its kind (call or meeting), title and platform when known, times and, once ended, a summary with an outcome line when one was written. Continue with nextCursor.",
		InputSchema: object([]interface{}{}, map[string]interface{}{
			"everyChat": map[string]interface{}{"type": "boolean"},
			"cursor":    map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 512},
			"limit":     map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumCallSessionsPage},
		}),
		OutputSchema: object([]interface{}{"sessions"}, map[string]interface{}{
			"sessions":   map[string]interface{}{"type": "array", "maxItems": MaximumCallSessionsPage, "items": callSessionSchema()},
			"nextCursor": map[string]interface{}{"type": "string"},
		}),
		SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
		Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
	}
}

func ReadCallTranscriptAction() skill.Action {
	text := map[string]interface{}{"type": "string"}
	return skill.Action{
		Name: ReadCallTranscript,
		Description: "Read what was said in a call session listed by list_call_sessions, oldest first: each person's turn with the speaker's label (empty when unknown) and each of your replies, with times. " +
			"heardCharacters on a reply means the listener cut it off after that many characters. Continue with afterSequence set to nextAfterSequence.",
		InputSchema: object([]interface{}{"callSessionId"}, map[string]interface{}{
			"callSessionId": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 128},
			"afterSequence": map[string]interface{}{"type": "integer", "minimum": 0},
			"limit":         map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumCallTranscriptPage},
		}),
		OutputSchema: object([]interface{}{"session", "entries"}, map[string]interface{}{
			"session": callSessionSchema(),
			"entries": map[string]interface{}{"type": "array", "maxItems": MaximumCallTranscriptPage, "items": object([]interface{}{"messageId", "sequence", "role", "text", "at"}, map[string]interface{}{
				"messageId": text, "sequence": map[string]interface{}{"type": "integer", "minimum": 1},
				"role":         map[string]interface{}{"type": "string", "enum": []interface{}{"person", "agent"}},
				"speakerLabel": text, "text": text, "at": text, "provisional": map[string]interface{}{"type": "boolean"},
				"heardCharacters": map[string]interface{}{"type": "integer", "minimum": 0},
			})},
			"nextAfterSequence": map[string]interface{}{"type": "integer", "minimum": 1},
		}),
		SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
		Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
	}
}
