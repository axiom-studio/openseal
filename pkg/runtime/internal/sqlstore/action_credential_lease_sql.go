package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/skill"
)

const ActionCredentialLeaseCleanupBatch = 128

// ActionCredentialLeaseDefinition reads, inside the redeeming transaction,
// the exact Skill definition a binding with action switches is bound to:
// which actions such a binding grants depends on it. A binding without
// switches grants exactly its allowedActions and needs none, so it returns nil.
func ActionCredentialLeaseDefinition(ctx context.Context, q RowQuerier, table func(string) string, placeholder func(int) string, binding *skill.Binding) (*skill.Definition, error) {
	if binding == nil || !binding.ActionSwitches {
		return nil, nil
	}
	var payload string
	err := q.QueryRowContext(ctx, `SELECT payload FROM `+table("skill_definitions")+` WHERE id=`+placeholder(1)+` AND version=`+placeholder(2)+` AND source_identity=`+placeholder(3),
		binding.SkillID, binding.SkillVersion, binding.SourceIdentity).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrActionCredentialLeaseMismatch
	}
	if err != nil {
		return nil, err
	}
	var definition skill.Definition
	if err := json.Unmarshal([]byte(payload), &definition); err != nil {
		return nil, err
	}
	return &definition, nil
}
