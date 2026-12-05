package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/skill"
)

// savedAccountReferencePrefix marks a credential reference to an account a
// person saved in the host's vault. Platform-supplied slots use other
// schemes (vault-collection:// for a collection the host fills at run time).
const savedAccountReferencePrefix = "vault://"

// bindingHoldsPersonAccount reports whether a binding was connected by a
// person: one of its credentials is an account they saved or their own
// sign-in. Only such a binding is a person's connection whose actions they
// switch; platform bindings grant exactly what the platform set.
func bindingHoldsPersonAccount(binding *skill.Binding) bool {
	for _, reference := range binding.Credentials {
		if strings.HasPrefix(reference.ID, savedAccountReferencePrefix) || skill.IsPersonCredentialReference(reference) {
			return true
		}
	}
	return false
}

// EnableActionSwitchesOnPersonConnections sets actionSwitches on every
// binding a person connected, so an action a newer version of their app adds
// is on until they switch it off. The binding's revision is kept so leases
// and conversation references pinned to it stay valid; it only grants more.
func EnableActionSwitchesOnPersonConnections(ctx context.Context, db ExecQuerier, table func(string) string, placeholder func(int) string) error {
	sqlite := placeholder(1) == "?"
	payloadText, payloadValue := "payload::text", placeholder(1)+"::jsonb"
	if sqlite {
		payloadText, payloadValue = "payload", placeholder(1)
	}
	rows, err := db.QueryContext(ctx, `SELECT scope_kind, scope_id, deployment_id, id, `+payloadText+` FROM `+table("skill_bindings")+
		` WHERE `+payloadText+` LIKE '%"credentials"%'`)
	if err != nil {
		return err
	}
	type rewrite struct {
		keys    [4]string
		payload string
	}
	var rewrites []rewrite
	for rows.Next() {
		var item rewrite
		var payload string
		if err := rows.Scan(&item.keys[0], &item.keys[1], &item.keys[2], &item.keys[3], &payload); err != nil {
			rows.Close()
			return err
		}
		var binding skill.Binding
		if err := json.Unmarshal([]byte(payload), &binding); err != nil {
			rows.Close()
			return fmt.Errorf("skill binding %s: %w", item.keys[3], err)
		}
		if binding.ActionSwitches || !bindingHoldsPersonAccount(&binding) {
			continue
		}
		// Rewrite the stored document, not the typed binding, so no field
		// this version does not know is lost.
		var document map[string]interface{}
		if err := json.Unmarshal([]byte(payload), &document); err != nil {
			rows.Close()
			return fmt.Errorf("skill binding %s: %w", item.keys[3], err)
		}
		document["actionSwitches"] = true
		encoded, err := json.Marshal(document)
		if err != nil {
			rows.Close()
			return err
		}
		item.payload = string(encoded)
		rewrites = append(rewrites, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range rewrites {
		if _, err := db.ExecContext(ctx, `UPDATE `+table("skill_bindings")+` SET payload = `+payloadValue+
			` WHERE scope_kind = `+placeholder(2)+` AND scope_id = `+placeholder(3)+` AND deployment_id = `+placeholder(4)+` AND id = `+placeholder(5),
			item.payload, item.keys[0], item.keys[1], item.keys[2], item.keys[3]); err != nil {
			return err
		}
	}
	return nil
}
