package skill

import (
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
)

// ResultSupersession is an action's declaration that its later results
// replace its earlier ones (Action.Supersedes).
type ResultSupersession = capability.ResultSupersession

// maxResultSupersessionKeyFieldBytes bounds one key field name.
const maxResultSupersessionKeyFieldBytes = 64

// validateResultSupersession checks an action's Supersedes declaration. Only
// a read (or an action with no side effect) may declare it: a write's result
// is the record of what was done and must stay in the conversation. A write
// may declare an ImagesOnly one, which keeps that record and drops only its
// images. Every key field must be a declared top-level property of the
// action's output schema, because the kernel reads the key from the output.
func validateResultSupersession(action Action) error {
	supersedes := action.Supersedes
	if supersedes == nil {
		return nil
	}
	switch {
	case action.SideEffect == SideEffectNone || action.SideEffect == SideEffectRead:
	case action.SideEffect == SideEffectWrite && supersedes.ImagesOnly:
	default:
		return fmt.Errorf("supersedes is only allowed on sideEffect none or read, or imagesOnly on write, not %q", action.SideEffect)
	}
	if group := supersedes.Group; group != "" && (group != strings.TrimSpace(group) || len(group) > maxResultSupersessionKeyFieldBytes) {
		return fmt.Errorf("supersedes group %q is invalid", group)
	}
	if len(supersedes.KeyFields) == 0 || len(supersedes.KeyFields) > capability.MaxResultSupersessionKeyFields {
		return fmt.Errorf("supersedes needs 1 to %d keyFields", capability.MaxResultSupersessionKeyFields)
	}
	properties, _ := action.OutputSchema["properties"].(map[string]interface{})
	seen := make(map[string]bool, len(supersedes.KeyFields))
	for _, field := range supersedes.KeyFields {
		if field == "" || field != strings.TrimSpace(field) || len(field) > maxResultSupersessionKeyFieldBytes {
			return fmt.Errorf("supersedes key field %q is invalid", field)
		}
		if seen[field] {
			return fmt.Errorf("supersedes key field %q is repeated", field)
		}
		seen[field] = true
		if _, ok := properties[field]; !ok {
			return fmt.Errorf("supersedes key field %q is not a property of the output schema", field)
		}
	}
	return nil
}
