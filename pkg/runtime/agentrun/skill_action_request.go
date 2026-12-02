package agentrun

// SkillActionRequestConnection asks the user, through a durable in-chat
// card, to connect one catalog app (or an MCP server address). It pauses the
// requesting Run until the connection is active or the card is dismissed.
const SkillActionRequestConnection = "request_connection"

// SkillActionRequestCredential asks the user, through a durable in-chat card,
// to save a credential in the host's vault. It is not Skill setup: nothing
// about a binding changes. The request never carries a secret value.
const SkillActionRequestCredential = "request_credential"

const SkillActionRequestSetup = "request_setup"

// SkillActionUpdateConnection changes the definition of one of the
// umbrella's service connections. When the fields a person enters change it
// shows a connect card, like request_connection, and pauses the Run.
const SkillActionUpdateConnection = "update_connection"

// OpensConnectCard reports the actions whose result may be a pending
// connect card that pauses the Run.
func OpensConnectCard(action string) bool {
	return action == SkillActionRequestConnection || action == SkillActionUpdateConnection
}
