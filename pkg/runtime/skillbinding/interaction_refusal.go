package skillbinding

import (
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
)

// interactionRequestOutputSchema describes a created interaction or a refusal
// the model must explain to the user.
func interactionRequestOutputSchema(key string) map[string]interface{} {
	return map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
		key:       map[string]interface{}{"type": "object"},
		"refused": map[string]interface{}{"type": "object"},
	}}
}

// interactionRequestRefusal is a user-correctable reason an in-chat
// interaction could not be created. The model receives it as a result and
// explains it; it never ends the Run.
type interactionRequestRefusal struct{ message string }

func (e *interactionRequestRefusal) Error() string { return e.message }

func refuseInteraction(message string) error { return &interactionRequestRefusal{message: message} }

// IsInteractionRequestAction reports whether name asks the user for setup, a
// credential or a connection (update_connection may show a connect card).
func IsInteractionRequestAction(name string) bool {
	return name == agentrun.SkillActionRequestSetup || name == agentrun.SkillActionRequestCredential || agentrun.OpensConnectCard(name)
}

// interactionRequestRefusalResult turns any failure to create an in-chat
// interaction into a model-visible result. A failed form request is a fact to
// explain to the user, not a reason to stop the attempt.
func interactionRequestRefusalResult(err error) map[string]interface{} {
	message := "The in-chat request could not be created right now."
	var refusal *interactionRequestRefusal
	var validation *models.SkillSetupValidationError
	switch {
	case errors.As(err, &refusal):
		message = refusal.message
	case errors.As(err, &validation):
		message = validation.Error()
	}
	return map[string]interface{}{"refused": map[string]interface{}{
		"message":     message,
		"instruction": "Nothing was shown to the user. Explain this briefly in your reply and what the user can do instead. Do not repeat the same request in this reply.",
	}}
}

// InteractionRequestRefused reports whether call succeeded with a refusal
// instead of showing the user a card.
func InteractionRequestRefused(call *models.ActionCall) bool {
	if call == nil || call.Status != models.ActionCallStatusSucceeded {
		return false
	}
	_, refused := call.Output["refused"].(map[string]interface{})
	return refused
}
