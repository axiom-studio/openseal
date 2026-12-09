package builtin

import "github.com/axiom-studio/openseal/pkg/skill"

func HistoryAction() skill.Action {
	return skill.Action{
		Name:        ReadConversationHistory,
		Description: "Retrieve visible original messages from this run's current conversation. The limit is a page size, not a history limit. Page backwards using nextBeforeSequence; use afterSequence to read chronologically after a known message, including later corrections, and continue with nextAfterSequence. afterSequence=0 starts at the oldest visible message. Read the rest of one original using messageId and nextOffsetBytes. Choose only one of messageId, beforeSequence, or afterSequence. Reads this chat, or with conversationId another chat that search_chats found.",
		InputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
			"conversationId": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 128},
			"messageId":      map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 128},
			"beforeSequence": map[string]interface{}{"type": "integer", "minimum": 0},
			"afterSequence":  map[string]interface{}{"type": "integer", "minimum": 0},
			"offsetBytes":    map[string]interface{}{"type": "integer", "minimum": 0},
			"limit":          map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 10},
		}},
		OutputSchema: map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"messages"}, "properties": map[string]interface{}{
			"messages": map[string]interface{}{"type": "array", "maxItems": 10, "items": map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"id", "sequence", "sender", "content", "offsetBytes", "createdAt", "intent"}, "properties": map[string]interface{}{
				"id": map[string]interface{}{"type": "string"}, "sequence": map[string]interface{}{"type": "integer", "minimum": 1},
				"sender":      map[string]interface{}{"type": "object", "required": []interface{}{"type", "id"}, "properties": map[string]interface{}{"type": map[string]interface{}{"type": "string"}, "id": map[string]interface{}{"type": "string"}}},
				"content":     map[string]interface{}{"type": "string", "maxLength": 4096},
				"offsetBytes": map[string]interface{}{"type": "integer", "minimum": 0}, "nextOffsetBytes": map[string]interface{}{"type": "integer", "minimum": 1},
				"createdAt": map[string]interface{}{"type": "string"}, "intent": map[string]interface{}{"type": "string"}, "replyToMessageId": map[string]interface{}{"type": "string"},
				"references": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}},
			}}},
			"nextBeforeSequence": map[string]interface{}{"type": "integer", "minimum": 1},
			"nextAfterSequence":  map[string]interface{}{"type": "integer", "minimum": 1},
		}},
		SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
		Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
	}
}

// MaximumChatSearchPage bounds one page of search_chats.
const MaximumChatSearchPage = 20

// SearchChatsAction finds the chats the person a Run acts for had with the
// Run's owner, in any chat of that owner; the host keeps it to those chats.
func SearchChatsAction() skill.Action {
	text := map[string]interface{}{"type": "string"}
	return skill.Action{
		Name: SearchChats,
		Description: "Find the chats the person you act for had with you, in any chat. With query: the chats whose title or messages contain its words, best match first, each with the message that matched. " +
			"Without: the chats themselves, newest first, or oldest first with oldest. Open one with read_conversation_history and its conversationId. Continue with offset set to nextOffset.",
		InputSchema: object([]interface{}{}, map[string]interface{}{
			"query":  map[string]interface{}{"type": "string", "maxLength": 256},
			"oldest": map[string]interface{}{"type": "boolean"},
			"offset": map[string]interface{}{"type": "integer", "minimum": 0},
			"limit":  map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumChatSearchPage},
		}),
		OutputSchema: object([]interface{}{"chats"}, map[string]interface{}{
			"chats": map[string]interface{}{"type": "array", "maxItems": MaximumChatSearchPage, "items": object([]interface{}{"conversationId", "title", "createdAt", "updatedAt"}, map[string]interface{}{
				"conversationId": text, "title": text, "createdAt": text, "updatedAt": text,
				"match": object([]interface{}{"messageId", "sequence", "sender", "excerpt", "createdAt"}, map[string]interface{}{
					"messageId": text, "sequence": map[string]interface{}{"type": "integer", "minimum": 1},
					"sender":  object([]interface{}{"type", "id"}, map[string]interface{}{"type": text, "id": text}),
					"excerpt": map[string]interface{}{"type": "string", "maxLength": 1024}, "createdAt": text,
				}),
			})},
			"nextOffset": map[string]interface{}{"type": "integer", "minimum": 1},
		}),
		SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
		Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
	}
}
