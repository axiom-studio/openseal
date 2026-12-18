package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
	"github.com/axiom-studio/openseal/pkg/skill"
)

func (s *Store) migrateActions(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS `+s.table("action_calls")+` (
			id TEXT NOT NULL, scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL,
			run_id TEXT NOT NULL, turn_id TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
			idempotency_key TEXT NOT NULL DEFAULT '', external_operation_digest TEXT NOT NULL DEFAULT '', approval_id TEXT NOT NULL DEFAULT '',
			available_at TIMESTAMPTZ NOT NULL, lease_owner TEXT NOT NULL DEFAULT '',
			lease_expires_at TIMESTAMPTZ, revision BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL,
			payload JSONB NOT NULL, PRIMARY KEY (scope_kind, scope_id, id), CHECK (revision > 0)
		);
		CREATE TABLE IF NOT EXISTS `+s.table("approval_checkpoints")+` (
			id TEXT NOT NULL, scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL,
			run_id TEXT NOT NULL, action_call_id TEXT NOT NULL, status TEXT NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL, revision BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL,
			payload JSONB NOT NULL, PRIMARY KEY (scope_kind, scope_id, id),
			UNIQUE (scope_kind, scope_id, action_call_id), CHECK (revision > 0)
		)`); err != nil {
		return err
	}
	statements := []string{
		`CREATE INDEX IF NOT EXISTS action_calls_run_idx ON ` + s.table("action_calls") + ` (scope_kind, scope_id, run_id, status, created_at)`,
		`CREATE INDEX IF NOT EXISTS action_calls_runnable_idx ON ` + s.table("action_calls") + ` (scope_kind, scope_id, status, available_at, lease_expires_at)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS action_calls_idempotency_idx ON ` + s.table("action_calls") + ` (scope_kind, scope_id, run_id, idempotency_key) WHERE idempotency_key <> ''`,
		`CREATE INDEX IF NOT EXISTS approval_checkpoints_run_idx ON ` + s.table("approval_checkpoints") + ` (scope_kind, scope_id, run_id, status, created_at)`,
		`CREATE INDEX IF NOT EXISTS approval_checkpoints_expiry_idx ON ` + s.table("approval_checkpoints") + ` (scope_kind, scope_id, status, expires_at)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+` (version, name) VALUES (5, 'governed actions and approvals') ON CONFLICT (version) DO NOTHING`)
	return err
}

func (s *Store) CreateActionProposal(ctx context.Context, proposal models.ActionProposalRecord) (*models.ActionProposalResult, error) {
	if err := models.ValidateActionProposalRecord(proposal); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	call := proposal.Call
	if replay, err := s.actionProposalReplayTx(ctx, tx, call); err != nil {
		return nil, err
	} else if replay != nil {
		return replay, tx.Commit()
	}
	// Runtime maintenance takes the exclusive side of this lock before its
	// idle check. New submissions hold the shared side through insertion.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 0))`,
		skillRuntimeMaintenanceLockKey(call.Scope, call.SkillID)); err != nil {
		return nil, err
	}
	// A receipt may have committed while the maintenance lock was acquired.
	if replay, err := s.actionProposalReplayTx(ctx, tx, call); err != nil {
		return nil, err
	} else if replay != nil {
		return replay, tx.Commit()
	}
	if gate, err := s.postgresSkillRuntimeMaintenanceActiveTx(ctx, tx, call.Scope, call.SkillID); err != nil {
		return nil, err
	} else if gate != nil {
		return nil, &models.SkillRuntimeMaintenanceError{Maintenance: *gate}
	}
	if proposal.RequireBindingFence {
		var bindingPayload string
		err := tx.QueryRowContext(ctx, `SELECT payload FROM `+s.table("skill_bindings")+`
			WHERE scope_kind=$1 AND scope_id=$2 AND deployment_id=$3 AND id=$4 FOR SHARE`,
			call.Scope.Kind, call.Scope.ID, call.DeploymentID, call.BindingID).Scan(&bindingPayload)
		if errors.Is(err, sql.ErrNoRows) {
			if err := models.ValidateActionSubmissionBinding(call, proposal.HostBinding); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			var binding skill.Binding
			if err := json.Unmarshal([]byte(bindingPayload), &binding); err != nil {
				return nil, err
			}
			if proposal.HostBinding != nil {
				return nil, skill.ErrBindingAmbiguous
			}
			if err := models.ValidateActionSubmissionBinding(call, &binding); err != nil {
				return nil, err
			}
		}
	}
	var currentRevision int64
	var currentStatus, currentLeaseOwner string
	var currentLeaseExpiry sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT revision, status, lease_owner, lease_expires_at FROM `+s.table("agent_runs")+`
		WHERE scope_kind = $1 AND scope_id = $2 AND id = $3 FOR UPDATE`, call.Scope.Kind, call.Scope.ID, call.RunID).
		Scan(&currentRevision, &currentStatus, &currentLeaseOwner, &currentLeaseExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrRunNotFound
	}
	if err != nil {
		return nil, err
	}
	// A concurrent proposal may have committed while we acquired the Run lock.
	// Replay remains valid even after the mutable binding was upgraded.
	if replay, err := s.actionProposalReplayTx(ctx, tx, call); err != nil {
		return nil, err
	} else if replay != nil {
		return replay, tx.Commit()
	}
	if call.ExternalOperationDigest != "" && call.DuplicateOfActionCallID == "" && models.ExternalOperationProtects(call.Status) {
		if _, lockErr := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
			externalOperationLockKey(call.Scope, call.ExternalOperationDigest)); lockErr != nil {
			return nil, lockErr
		}
		existing, lookupErr := s.getActionByExternalOperation(ctx, tx, call.Scope, call.ExternalOperationDigest, false)
		if lookupErr != nil && !errors.Is(lookupErr, models.ErrActionNotFound) {
			return nil, lookupErr
		}
		if existing != nil {
			return nil, &models.ExternalOperationConflictError{Prior: existing}
		}
	}
	if proposal.Nested != nil {
		// The Run row lock taken above serializes nested proposals of one
		// Turn, so the counts below cannot race another admission.
		state := models.NestedActionTurnState{RunStatus: models.AgentRunStatus(currentStatus), RunLeaseOwner: currentLeaseOwner}
		if currentLeaseExpiry.Valid {
			state.RunLeaseExpiry = &currentLeaseExpiry.Time
		}
		turn := &models.AgentTurn{}
		var turnLeaseExpiry sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT run_id, status, lease_owner, lease_expires_at FROM `+s.table("agent_turns")+`
			WHERE scope_kind = $1 AND scope_id = $2 AND id = $3`, call.Scope.Kind, call.Scope.ID, call.TurnID).
			Scan(&turn.RunID, &turn.Status, &turn.LeaseOwner, &turnLeaseExpiry)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			if turnLeaseExpiry.Valid {
				turn.LeaseExpiresAt = &turnLeaseExpiry.Time
			}
			state.Turn = turn
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE status IN ($1, $2, $3)) FROM `+s.table("action_calls")+`
			WHERE scope_kind = $4 AND scope_id = $5 AND run_id = $6 AND turn_id = $7 AND payload->>'origin' = $8`,
			models.NestedActionUnfinishedStatuses[0], models.NestedActionUnfinishedStatuses[1], models.NestedActionUnfinishedStatuses[2],
			call.Scope.Kind, call.Scope.ID, call.RunID, call.TurnID, string(models.ActionOriginVM)).Scan(&state.TotalCalls, &state.UnfinishedCalls); err != nil {
			return nil, err
		}
		if err := proposal.Nested.Admit(call, state); err != nil {
			return nil, err
		}
	} else {
		if call.Origin == models.ActionOriginLoop && models.AgentRunStatus(currentStatus) != models.AgentRunStatusRunning {
			return nil, models.ErrLeaseLost
		}
		if proposal.Run != nil && (currentRevision != proposal.ExpectedRunRevision || proposal.Run.Revision != proposal.ExpectedRunRevision+1) {
			return nil, models.ErrRevisionConflict
		}
	}
	if proposal.Lease != nil && (currentLeaseOwner != proposal.Lease.WorkerID || !currentLeaseExpiry.Valid || !currentLeaseExpiry.Time.After(proposal.Lease.Now)) {
		return nil, models.ErrLeaseLost
	}
	if err := s.insertPostgresActionCallTx(ctx, tx, call); err != nil {
		return nil, err
	}
	if proposal.Approval != nil {
		approvalPayload, err := json.Marshal(proposal.Approval)
		if err != nil {
			return nil, err
		}
		approval := proposal.Approval
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+s.table("approval_checkpoints")+`
			(id, scope_kind, scope_id, run_id, action_call_id, status, expires_at, revision, created_at, payload)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb)`, approval.ID, approval.Scope.Kind, approval.Scope.ID,
			approval.RunID, approval.ActionCallID, approval.Status, approval.ExpiresAt, approval.Revision, approval.CreatedAt, string(approvalPayload)); err != nil {
			return nil, err
		}
	}
	if proposal.Run != nil {
		if err := s.updateAgentRunTx(ctx, tx, proposal.Run, proposal.ExpectedRunRevision); err != nil {
			return nil, err
		}
	}
	event, err := s.insertActivityTx(ctx, tx, proposal.Event)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &models.ActionProposalResult{Call: models.CloneActionCall(call), Approval: models.CloneApprovalCheckpoint(proposal.Approval), Run: models.CloneAgentRun(proposal.Run), Event: event, Created: true}, nil
}

// insertPostgresActionCallTx inserts call as it is.
func (s *Store) insertPostgresActionCallTx(ctx context.Context, tx *sql.Tx, call *models.ActionCall) error {
	callPayload, err := json.Marshal(call)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+s.table("action_calls")+`
		(id, scope_kind, scope_id, run_id, turn_id, status, idempotency_key, external_operation_digest, approval_id, available_at,
		 lease_owner, lease_expires_at, revision, created_at, payload, deployment_id, binding_id, binding_revision, skill_id, skill_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15::jsonb,$16,$17,$18,$19,$20)`, call.ID, call.Scope.Kind, call.Scope.ID,
		call.RunID, call.TurnID, call.Status, call.IdempotencyKey, models.ExternalOperationClaimDigest(call), call.ApprovalID, call.AvailableAt, call.LeaseOwner,
		call.LeaseExpiresAt, call.Revision, call.CreatedAt, string(callPayload), call.DeploymentID, call.BindingID, call.BindingRevision, call.SkillID, call.SkillVersion)
	return err
}

func (s *Store) actionProposalReplayTx(ctx context.Context, tx *sql.Tx, call *models.ActionCall) (*models.ActionProposalResult, error) {
	if call.IdempotencyKey == "" {
		return nil, nil
	}
	existing, err := s.getActionByIdempotency(ctx, tx, call.Scope, call.RunID, call.IdempotencyKey)
	if errors.Is(err, models.ErrActionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if existing.InvocationDigest != call.InvocationDigest {
		return nil, models.ErrIdempotencyConflict
	}
	var approval *models.ApprovalCheckpoint
	if existing.ApprovalID != "" {
		approval, err = s.getApprovalByID(ctx, tx, call.Scope, existing.ApprovalID, false)
		if err != nil {
			return nil, err
		}
	}
	return &models.ActionProposalResult{Call: existing, Approval: approval, Created: false}, nil
}

func (s *Store) GetActionCall(ctx context.Context, scope models.Scope, actionID string) (*models.ActionCall, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.getActionByID(ctx, s.db, scope, actionID, false)
}

func (s *Store) ListActionCalls(ctx context.Context, filter models.ActionFilter) ([]*models.ActionCall, error) {
	if err := filter.Scope.Validate(); err != nil {
		return nil, err
	}
	column := `payload`
	if filter.WithoutModelMedia {
		// Postgres drops the image before the row leaves the database, so
		// neither the transfer nor the decode pays for it.
		column = `payload #- '{output,` + models.ActionOutputModelMedia + `}'`
	}
	query := `SELECT ` + column + ` FROM ` + s.table("action_calls") + ` WHERE scope_kind = $1 AND scope_id = $2`
	args := []interface{}{filter.Scope.Kind, filter.Scope.ID}
	if filter.RunID != "" {
		args = append(args, filter.RunID)
		query += ` AND run_id = $` + strconv.Itoa(len(args))
	}
	if len(filter.Status) > 0 {
		statuses := make([]string, 0, len(filter.Status))
		for _, status := range filter.Status {
			statuses = append(statuses, string(status))
		}
		args = append(args, pq.Array(statuses))
		query += ` AND status = ANY($` + strconv.Itoa(len(args)) + `)`
	}
	query += ` ORDER BY created_at, id`
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += ` LIMIT $` + strconv.Itoa(len(args))
	}
	if filter.Offset > 0 {
		args = append(args, filter.Offset)
		query += ` OFFSET $` + strconv.Itoa(len(args))
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]*models.ActionCall, 0)
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		call, err := sqlstore.DecodeActionCall(payload)
		if err != nil {
			return nil, err
		}
		result = append(result, call)
	}
	return result, rows.Err()
}

func (s *Store) GetActionCallByExternalOperation(ctx context.Context, scope models.Scope, digest string) (*models.ActionCall, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if err := models.ValidateSHA256Digest(digest); err != nil {
		return nil, err
	}
	return s.getActionByExternalOperation(ctx, s.db, scope, digest, false)
}

func (s *Store) GetApproval(ctx context.Context, scope models.Scope, approvalID string) (*models.ApprovalCheckpoint, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.getApprovalByID(ctx, s.db, scope, approvalID, false)
}

func (s *Store) ListApprovals(ctx context.Context, filter models.ApprovalFilter) ([]*models.ApprovalCheckpoint, error) {
	if err := filter.Scope.Validate(); err != nil {
		return nil, err
	}
	query := `SELECT a.payload FROM ` + s.table("approval_checkpoints") + ` a`
	args := []interface{}{filter.Scope.Kind, filter.Scope.ID}
	if filter.Owner != nil {
		if err := filter.Owner.Validate(); err != nil {
			return nil, err
		}
	}
	if filter.Owner != nil || filter.ConversationID != "" {
		query += ` JOIN ` + s.table("agent_runs") + ` r ON r.scope_kind = a.scope_kind AND r.scope_id = a.scope_id AND r.id = a.run_id`
	}
	var conversationExpr, triggerExpr string
	if filter.ConversationID != "" {
		query += ` LEFT JOIN ` + s.table("agent_runs") + ` root ON root.scope_kind = r.scope_kind AND root.scope_id = r.scope_id AND root.id = r.root_run_id`
		conversationExpr = `COALESCE(NULLIF(r.payload->'context'->>'conversationId', ''), root.payload->'context'->>'conversationId', '')`
		triggerExpr = `COALESCE(NULLIF(r.payload->'context'->>'triggerMessageId', ''), root.payload->'context'->>'triggerMessageId', '')`
		query = strings.Replace(query, "SELECT a.payload", "SELECT a.payload, "+conversationExpr+", "+triggerExpr, 1)
	}
	query += ` WHERE a.scope_kind = $1 AND a.scope_id = $2`
	if filter.Owner != nil {
		ownerType, ownerID := `r.payload->'owner'->>'type'`, `r.payload->'owner'->>'id'`
		if filter.ConversationID != "" {
			ownerType, ownerID = `COALESCE(root.payload->'owner'->>'type', r.payload->'owner'->>'type')`, `COALESCE(root.payload->'owner'->>'id', r.payload->'owner'->>'id')`
		}
		query += " AND " + ownerType + " = $3 AND " + ownerID + " = $4"
		args = append(args, filter.Owner.Type, filter.Owner.ID)
	}
	if filter.ConversationID != "" {
		args = append(args, filter.ConversationID)
		query += " AND (" + conversationExpr + " = $" + strconv.Itoa(len(args))
		if filter.IncludeUnscoped {
			query += " OR " + conversationExpr + " = ''"
		}
		query += ")"
	}
	if filter.RunID != "" {
		args = append(args, filter.RunID)
		query += ` AND a.run_id = $` + strconv.Itoa(len(args))
	}
	if filter.RunIDs != nil {
		if len(filter.RunIDs) == 0 {
			return []*models.ApprovalCheckpoint{}, nil
		}
		args = append(args, pq.Array(filter.RunIDs))
		query += ` AND a.run_id = ANY($` + strconv.Itoa(len(args)) + `)`
	}
	if len(filter.Status) > 0 {
		statuses := make([]string, 0, len(filter.Status))
		for _, status := range filter.Status {
			statuses = append(statuses, string(status))
		}
		args = append(args, pq.Array(statuses))
		query += ` AND a.status = ANY($` + strconv.Itoa(len(args)) + `)`
	}
	if filter.NewestFirst {
		query += ` ORDER BY a.created_at DESC, a.id DESC`
	} else {
		query += ` ORDER BY a.created_at, a.id`
	}
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += ` LIMIT $` + strconv.Itoa(len(args))
	}
	if filter.Offset > 0 {
		args = append(args, filter.Offset)
		query += ` OFFSET $` + strconv.Itoa(len(args))
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]*models.ApprovalCheckpoint, 0)
	for rows.Next() {
		var payload string
		projection := &models.ApprovalConversationContext{}
		var scanErr error
		if filter.ConversationID != "" {
			scanErr = rows.Scan(&payload, &projection.ConversationID, &projection.TriggerMessageID)
		} else {
			scanErr = rows.Scan(&payload)
		}
		if scanErr != nil {
			return nil, scanErr
		}
		approval, err := sqlstore.DecodeApproval(payload)
		if err != nil {
			return nil, err
		}
		if filter.ConversationID != "" {
			approval.ConversationContext = projection
		}
		result = append(result, approval)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) ResolveApproval(ctx context.Context, resolution models.ApprovalResolutionRecord) (*models.ApprovalResolutionResult, error) {
	if err := models.ValidateApprovalResolutionRecord(resolution); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var runPayload string
	err = tx.QueryRowContext(ctx, `SELECT payload FROM `+s.table("agent_runs")+` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3 FOR UPDATE`, resolution.Approval.Scope.Kind, resolution.Approval.Scope.ID, resolution.Approval.RunID).Scan(&runPayload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrRunNotFound
	}
	if err != nil {
		return nil, err
	}
	currentRun, err := sqlstore.DecodeAgentRun(runPayload)
	if err != nil {
		return nil, err
	}
	currentApproval, err := s.getApprovalByID(ctx, tx, resolution.Approval.Scope, resolution.Approval.ID, true)
	if err != nil {
		return nil, err
	}
	currentCall, err := s.getActionByID(ctx, tx, resolution.Call.Scope, resolution.Call.ID, true)
	if err != nil {
		return nil, err
	}
	if currentApproval.Status != models.ApprovalStatusPending {
		if currentApproval.DecisionID != "" && currentApproval.DecisionID == resolution.Approval.DecisionID {
			if err := tx.Commit(); err != nil {
				return nil, err
			}
			return &models.ApprovalResolutionResult{Approval: currentApproval, Call: currentCall, Run: currentRun, Resolved: false}, nil
		}
		return nil, models.ErrApprovalResolved
	}
	if currentApproval.Revision != resolution.ExpectedApprovalRevision || currentCall.Revision != resolution.ExpectedCallRevision ||
		resolution.Approval.Revision != resolution.ExpectedApprovalRevision+1 || resolution.Call.Revision != resolution.ExpectedCallRevision+1 ||
		resolution.Run != nil && (currentRun.Revision != resolution.ExpectedRunRevision || resolution.Run.Revision != resolution.ExpectedRunRevision+1) {
		return nil, models.ErrRevisionConflict
	}
	approvalPayload, err := json.Marshal(resolution.Approval)
	if err != nil {
		return nil, err
	}
	callPayload, err := json.Marshal(resolution.Call)
	if err != nil {
		return nil, err
	}
	if err := rowsOne(tx.ExecContext(ctx, `UPDATE `+s.table("approval_checkpoints")+` SET status=$1, expires_at=$2, revision=$3, payload=$4::jsonb
		WHERE scope_kind=$5 AND scope_id=$6 AND id=$7 AND revision=$8 AND status=$9`, resolution.Approval.Status, resolution.Approval.ExpiresAt,
		resolution.Approval.Revision, string(approvalPayload), resolution.Approval.Scope.Kind, resolution.Approval.Scope.ID, resolution.Approval.ID,
		resolution.ExpectedApprovalRevision, models.ApprovalStatusPending)); err != nil {
		return nil, err
	}
	if err := rowsOne(tx.ExecContext(ctx, `UPDATE `+s.table("action_calls")+` SET status=$1, available_at=$2, lease_owner=$3, lease_expires_at=$4, revision=$5, payload=$6::jsonb
		WHERE scope_kind=$7 AND scope_id=$8 AND id=$9 AND revision=$10`, resolution.Call.Status, resolution.Call.AvailableAt,
		resolution.Call.LeaseOwner, resolution.Call.LeaseExpiresAt, resolution.Call.Revision, string(callPayload), resolution.Call.Scope.Kind,
		resolution.Call.Scope.ID, resolution.Call.ID, resolution.ExpectedCallRevision)); err != nil {
		return nil, err
	}
	resolvedRun := currentRun
	if resolution.Run != nil {
		resolvedRun = resolution.Run
		if err := s.updateAgentRunTx(ctx, tx, resolution.Run, resolution.ExpectedRunRevision); err != nil {
			return nil, err
		}
	}
	event, err := s.insertActivityTx(ctx, tx, resolution.Event)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &models.ApprovalResolutionResult{Approval: models.CloneApprovalCheckpoint(resolution.Approval), Call: models.CloneActionCall(resolution.Call), Run: models.CloneAgentRun(resolvedRun), Event: event, Resolved: true}, nil
}

func (s *Store) ClaimNextAction(ctx context.Context, claim models.ActionClaim) (*models.ActionCall, error) {
	if err := claim.Validate(); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var payload string
	err = tx.QueryRowContext(ctx, `SELECT c.payload FROM `+s.table("action_calls")+` c
		WHERE c.scope_kind=$1 AND c.scope_id=$2 AND ((c.status=$3 AND c.available_at <= $5) OR (c.status=$4 AND (c.lease_expires_at IS NULL OR c.lease_expires_at <= $5)))
		AND NOT EXISTS (SELECT 1 FROM `+s.table("agent_runs")+` r WHERE r.scope_kind=c.scope_kind AND r.scope_id=c.scope_id AND r.id=c.run_id
			AND r.status='paused' AND r.payload->>'pausedFrom'='waiting_for_dependency'
			AND r.payload#>>'{pausedWakeCondition,type}'='action' AND r.payload#>>'{pausedWakeCondition,reference}'=c.id)
		AND NOT EXISTS (SELECT 1 FROM `+s.table("skill_runtime_maintenance")+` m WHERE m.scope_kind=c.scope_kind AND m.scope_id=c.scope_id
			AND m.skill_id=c.skill_id AND m.active)
		AND (CASE WHEN $6 <> '' THEN c.id=$6 AND c.payload->>'execution' IN ($7, $9)
			ELSE NOT (COALESCE(c.payload->>'execution', '')=$7 AND c.status=$3 AND c.available_at > $8)
				AND NOT (COALESCE(c.payload->>'execution', '')=$9 AND EXISTS (SELECT 1 FROM `+s.table("agent_runs")+` r2
					WHERE r2.scope_kind=c.scope_kind AND r2.scope_id=c.scope_id AND r2.id=c.run_id
					AND r2.status NOT IN ('completed','failed','canceled'))) END)
		ORDER BY c.available_at, c.created_at, c.id FOR UPDATE OF c SKIP LOCKED LIMIT 1`, claim.Scope.Kind, claim.Scope.ID,
		models.ActionCallStatusReady, models.ActionCallStatusRunning, claim.Now, claim.OwnActionID, string(models.ActionExecutionHost), claim.HostReadyCutoff(),
		string(models.ActionExecutionLoop)).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	selected, err := sqlstore.DecodeActionCall(payload)
	if err != nil {
		return nil, err
	}
	previousRevision := selected.Revision
	expires := claim.Now.Add(claim.LeaseDuration)
	selected.RecoveredRunning = selected.RecoveredRunning || selected.Status == models.ActionCallStatusRunning
	selected.Status, selected.LeaseOwner, selected.LeaseExpiresAt = models.ActionCallStatusRunning, claim.WorkerID, &expires
	selected.Attempt++
	selected.Revision++
	selected.UpdatedAt = claim.Now
	if selected.StartedAt == nil {
		selected.StartedAt = &claim.Now
	}
	updatedPayload, err := json.Marshal(selected)
	if err != nil {
		return nil, err
	}
	if err := rowsOne(tx.ExecContext(ctx, `UPDATE `+s.table("action_calls")+` SET status=$1, lease_owner=$2, lease_expires_at=$3, revision=$4, payload=$5::jsonb
		WHERE scope_kind=$6 AND scope_id=$7 AND id=$8 AND revision=$9`, selected.Status, selected.LeaseOwner, selected.LeaseExpiresAt,
		selected.Revision, string(updatedPayload), selected.Scope.Kind, selected.Scope.ID, selected.ID, previousRevision)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return selected, nil
}

func (s *Store) RenewActionLease(ctx context.Context, scope models.Scope, actionID, workerID string, now time.Time, leaseDuration time.Duration) (*models.ActionCall, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(workerID) == "" || now.IsZero() || leaseDuration <= 0 {
		return nil, errors.New("worker, current time, and lease duration are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := s.getActionByID(ctx, tx, scope, actionID, true)
	if err != nil {
		return nil, err
	}
	if current.Status != models.ActionCallStatusRunning || current.LeaseOwner != workerID || current.LeaseExpiresAt == nil || !current.LeaseExpiresAt.After(now) {
		return nil, models.ErrLeaseLost
	}
	previousRevision := current.Revision
	expires := now.Add(leaseDuration)
	current.LeaseExpiresAt, current.UpdatedAt, current.Revision = &expires, now, current.Revision+1
	payload, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	if err := rowsOne(tx.ExecContext(ctx, `UPDATE `+s.table("action_calls")+` SET lease_expires_at=$1, revision=$2, payload=$3::jsonb
		WHERE scope_kind=$4 AND scope_id=$5 AND id=$6 AND revision=$7 AND lease_owner=$8`, expires, current.Revision,
		string(payload), scope.Kind, scope.ID, actionID, previousRevision, workerID)); err != nil {
		if errors.Is(err, models.ErrRevisionConflict) {
			return nil, models.ErrLeaseLost
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return current, nil
}

func (s *Store) PersistActionExecution(ctx context.Context, execution models.ActionExecutionRecord) (*models.ActionExecutionResult, error) {
	if err := models.ValidateActionExecutionRecord(execution); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	currentCall, err := s.getActionByID(ctx, tx, execution.Call.Scope, execution.Call.ID, true)
	if err != nil {
		return nil, err
	}
	if currentCall.RunID != execution.Call.RunID {
		return nil, models.ErrInvalidScope
	}
	if currentCall.Revision != execution.ExpectedCallRevision || execution.Call.Revision != execution.ExpectedCallRevision+1 {
		return nil, models.ErrRevisionConflict
	}
	if currentCall.Status != models.ActionCallStatusRunning || currentCall.LeaseOwner != execution.WorkerID || currentCall.LeaseExpiresAt == nil || !currentCall.LeaseExpiresAt.After(execution.Now) {
		return nil, models.ErrLeaseLost
	}
	var currentRunRevision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM `+s.table("agent_runs")+` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3 FOR UPDATE`, currentCall.Scope.Kind, currentCall.Scope.ID, currentCall.RunID).Scan(&currentRunRevision); errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrRunNotFound
	} else if err != nil {
		return nil, err
	}
	if currentRunRevision != execution.ExpectedRunRevision || execution.Run != nil && execution.Run.Revision != execution.ExpectedRunRevision+1 {
		return nil, models.ErrRevisionConflict
	}
	callPayload, err := json.Marshal(execution.Call)
	if err != nil {
		return nil, err
	}
	if err := rowsOne(tx.ExecContext(ctx, `UPDATE `+s.table("action_calls")+` SET status=$1, available_at=$2, lease_owner=$3, lease_expires_at=$4, revision=$5, payload=$6::jsonb
		WHERE scope_kind=$7 AND scope_id=$8 AND id=$9 AND revision=$10 AND lease_owner=$11`, execution.Call.Status,
		execution.Call.AvailableAt, execution.Call.LeaseOwner, execution.Call.LeaseExpiresAt, execution.Call.Revision, string(callPayload),
		execution.Call.Scope.Kind, execution.Call.Scope.ID, execution.Call.ID, execution.ExpectedCallRevision, execution.WorkerID)); err != nil {
		if errors.Is(err, models.ErrRevisionConflict) {
			return nil, models.ErrLeaseLost
		}
		return nil, err
	}
	if execution.Run != nil {
		if err := s.updateAgentRunTx(ctx, tx, execution.Run, execution.ExpectedRunRevision); err != nil {
			return nil, err
		}
	}
	if execution.CreatedFromBuilderConversationID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE `+s.table("conversations")+` SET builder_draft_requester=NULL WHERE scope_kind=$1 AND scope_id=$2 AND id=$3`,
			execution.Call.Scope.Kind, execution.Call.Scope.ID, execution.CreatedFromBuilderConversationID); err != nil {
			return nil, err
		}
	}
	event, err := s.insertActivityTx(ctx, tx, execution.Event)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &models.ActionExecutionResult{Call: models.CloneActionCall(execution.Call), Run: models.CloneAgentRun(execution.Run), Event: event}, nil
}

func (s *Store) getActionByID(ctx context.Context, queryer sqlstore.RowQuerier, scope models.Scope, id string, lock bool) (*models.ActionCall, error) {
	query := `SELECT payload FROM ` + s.table("action_calls") + ` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3`
	if lock {
		query += ` FOR UPDATE`
	}
	var payload string
	if err := queryer.QueryRowContext(ctx, query, scope.Kind, scope.ID, id).Scan(&payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, models.ErrActionNotFound
		}
		return nil, err
	}
	return sqlstore.DecodeActionCall(payload)
}

func (s *Store) GetActionCallByIdempotencyKey(ctx context.Context, scope models.Scope, runID, key string) (*models.ActionCall, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(runID) == "" || key == "" {
		return nil, models.ErrActionNotFound
	}
	return s.getActionByIdempotency(ctx, s.db, scope, runID, key)
}

func (s *Store) getActionByIdempotency(ctx context.Context, queryer sqlstore.RowQuerier, scope models.Scope, runID, key string) (*models.ActionCall, error) {
	var payload string
	if err := queryer.QueryRowContext(ctx, `SELECT payload FROM `+s.table("action_calls")+` WHERE scope_kind=$1 AND scope_id=$2 AND run_id=$3 AND idempotency_key=$4`, scope.Kind, scope.ID, runID, key).Scan(&payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, models.ErrActionNotFound
		}
		return nil, err
	}
	return sqlstore.DecodeActionCall(payload)
}

func (s *Store) getActionByExternalOperation(ctx context.Context, queryer sqlstore.RowQuerier, scope models.Scope, digest string, lock bool) (*models.ActionCall, error) {
	query := `SELECT payload FROM ` + s.table("action_calls") + `
		WHERE scope_kind=$1 AND scope_id=$2 AND external_operation_digest=$3
		AND status IN ('ready','waiting_for_approval','running','succeeded','compensating','compensated')`
	if lock {
		query += ` FOR UPDATE`
	}
	var payload string
	if err := queryer.QueryRowContext(ctx, query, scope.Kind, scope.ID, digest).Scan(&payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, models.ErrActionNotFound
		}
		return nil, err
	}
	return sqlstore.DecodeActionCall(payload)
}

func (s *Store) getApprovalByID(ctx context.Context, queryer sqlstore.RowQuerier, scope models.Scope, id string, lock bool) (*models.ApprovalCheckpoint, error) {
	query := `SELECT payload FROM ` + s.table("approval_checkpoints") + ` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3`
	if lock {
		query += ` FOR UPDATE`
	}
	var payload string
	if err := queryer.QueryRowContext(ctx, query, scope.Kind, scope.ID, id).Scan(&payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, models.ErrApprovalNotFound
		}
		return nil, err
	}
	return sqlstore.DecodeApproval(payload)
}

func (s *Store) updateAgentRunTx(ctx context.Context, tx *sql.Tx, run *models.AgentRun, expectedRevision int64) error {
	payload, err := json.Marshal(run)
	if err != nil {
		return err
	}
	if err := rowsOne(tx.ExecContext(ctx, `UPDATE `+s.table("agent_runs")+` SET status=$1, priority=$2, assigned_agent_id=$3, revision=$4,
		deadline=$5, available_at=$6, queue_entered_at=$7, lease_owner=$8, lease_expires_at=$9, last_claimed_at=$10, attempt=$11, payload=$12::jsonb
		WHERE scope_kind=$13 AND scope_id=$14 AND id=$15 AND revision=$16 AND COALESCE(payload->>'actingUser','')=$17`, run.Status, run.Priority, run.AssignedAgentID, run.Revision,
		run.Deadline, run.AvailableAt, run.QueueEnteredAt, run.LeaseOwner, run.LeaseExpiresAt, run.LastClaimedAt, run.Attempt,
		string(payload), run.Scope.Kind, run.Scope.ID, run.ID, expectedRevision, run.ActingUser)); err != nil {
		return err
	}
	return nil
}

func (s *Store) insertActivityTx(ctx context.Context, tx *sql.Tx, value *models.ActivityEvent) (*models.ActivityEvent, error) {
	event := models.CloneActivityEvent(value)
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM `+s.table("agent_runs")+` WHERE scope_kind=$1 AND scope_id=$2 AND id=$3 FOR UPDATE`, event.Scope.Kind, event.Scope.ID, event.RunID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, models.ErrRunNotFound
		}
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM `+s.table("run_activity")+` WHERE scope_kind=$1 AND scope_id=$2 AND run_id=$3`, event.Scope.Kind, event.Scope.ID, event.RunID).Scan(&event.Sequence); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+s.table("run_activity")+` (scope_kind,scope_id,run_id,sequence,id,event_type,created_at,payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb)`, event.Scope.Kind, event.Scope.ID, event.RunID, event.Sequence, event.ID, event.EventType, event.CreatedAt, string(payload)); err != nil {
		return nil, err
	}
	return event, nil
}

func rowsOne(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return models.ErrRevisionConflict
	}
	return nil
}
