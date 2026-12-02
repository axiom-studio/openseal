package agentrun

// SkillActionRequestConnection asks the user, through a durable in-chat
// card, to connect one catalog app, an MCP server address or a service
// connection (an API, database, website login or payment card). It pauses the
// requesting Run until the connection is active or the card is dismissed.
const SkillActionRequestConnection = "request_connection"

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
