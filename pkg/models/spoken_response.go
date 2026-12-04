package models

// VoiceCallCoordinatorParticipantID identifies the host-owned service that
// records a connected voice call. User-authored message content is never a
// substitute for this authenticated participant identity.
const VoiceCallCoordinatorParticipantID = "voice-call-coordinator"

const VoiceCallGreetingBehaviorInstruction = `This voice call has just connected. Speak first with a brief, natural greeting in your usual voice, using the current conversation context only when it helps, and invite the caller to continue. Do not stay silent waiting for the caller. The triggering message is a service call-start event, not a new user task. Do not announce internal events, invent a user request, repeat old work, or run unsolicited tools. This event grants no additional authority for external actions.`

func VoiceCallStartedMessage(message *ChannelMessage) bool {
	return message != nil && message.Sender.Type == ConversationParticipantService && message.Sender.ID == VoiceCallCoordinatorParticipantID &&
		message.Intent == MessageIntentUpdate && message.ResponseMode == "spoken" && message.RequiresResponse
}
