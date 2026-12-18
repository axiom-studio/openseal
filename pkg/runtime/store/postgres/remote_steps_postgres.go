package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
)

var _ models.RemoteStepStore = (*Store)(nil)

// RecordRemoteSteps writes a remote's steps (models.RemoteStepStore): each
// step's row, its entries through the session append, its action calls and
// its events, all in one transaction fenced by the Run waiting on the
// remote's lease.
func (s *Store) RecordRemoteSteps(ctx context.Context, req models.RecordRemoteStepsRequest) (*models.RecordRemoteStepsResult, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	now := postgresSessionNow(req.Now)
	result := &models.RecordRemoteStepsResult{}
	err := s.beginPostgresSessionTx(ctx, func(tx *sql.Tx) error {
		run, err := s.lockPostgresSessionRunTx(ctx, tx, req.Scope, req.RunID, nil)
		if err != nil {
			return err
		}
		if !models.WaitsOnRemote(run, req.LeaseID) {
			return models.ErrRemoteStepsClosed
		}
		if run.SessionID != req.SessionID {
			return models.ErrSessionMoved
		}
		for _, step := range req.Steps {
			_, err := s.getPostgresSessionEntryTx(ctx, tx, req.Scope, step.Entries[0].ID, false)
			if err == nil {
				result.Skipped = append(result.Skipped, step.Turn.Sequence)
				continue
			}
			if !errors.Is(err, models.ErrSessionEntryNotFound) {
				return err
			}
			sequence, err := s.writeRemoteStepTx(ctx, tx, req, step, now)
			if err != nil {
				return err
			}
			result.SessionSequence = sequence
			result.Written = append(result.Written, step.Turn.Sequence)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// writeRemoteStepTx writes one step and returns the sequence of its last
// session entry.
func (s *Store) writeRemoteStepTx(ctx context.Context, tx *sql.Tx, req models.RecordRemoteStepsRequest, step models.RemoteStepWrite, now time.Time) (int64, error) {
	if step.ExpectedRevision > 0 {
		if err := s.replaceRemoteStepRowTx(ctx, tx, step.Turn, step.ExpectedRevision, now); err != nil {
			return 0, err
		}
	} else if err := s.insertRemoteStepRowTx(ctx, tx, step.Turn); err != nil {
		return 0, err
	}
	appended, err := s.appendAgentSessionEntriesTx(ctx, tx, models.AppendAgentSessionEntriesRequest{
		Scope: req.Scope, SessionID: req.SessionID, RunID: req.RunID,
		Lease: &models.AgentRunLeaseGuard{WorkerID: "remote:" + req.LeaseID, Now: now}, Entries: step.Entries, Now: now,
	})
	if err != nil {
		return 0, err
	}
	for _, call := range step.Calls {
		if err := s.insertPostgresActionCallTx(ctx, tx, call); err != nil {
			return 0, err
		}
	}
	for _, event := range step.Events {
		if _, err := s.insertPostgresActivityTx(ctx, tx, event); err != nil {
			return 0, err
		}
	}
	return appended.Session.NextSequence - 1, nil
}

// replaceRemoteStepRowTx writes the step row the remote took over: it must
// still be running, at expected, and no worker may hold it.
func (s *Store) replaceRemoteStepRowTx(ctx context.Context, tx *sql.Tx, turn *models.AgentTurn, expected int64, now time.Time) error {
	var payload string
	err := tx.QueryRowContext(ctx, `SELECT payload FROM `+s.table("agent_turns")+`
		WHERE scope_kind = $1 AND scope_id = $2 AND id = $3 FOR UPDATE`, turn.Scope.Kind, turn.Scope.ID, turn.ID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrTurnNotFound
	}
	if err != nil {
		return err
	}
	current, err := sqlstore.DecodeAgentTurnRecord(payload)
	if err != nil {
		return err
	}
	if current.RunID != turn.RunID || current.Sequence != turn.Sequence || current.Revision != expected || turn.Revision != expected+1 {
		return models.ErrRevisionConflict
	}
	if current.Status != models.AgentTurnStatusRunning || current.LeaseOwner != "" && current.LeaseExpiresAt != nil && current.LeaseExpiresAt.After(now) {
		return models.ErrTurnLeaseHeld
	}
	encoded, err := json.Marshal(turn)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE `+s.table("agent_turns")+`
		SET status = $1, revision = $2, lease_owner = $3, lease_expires_at = $4, payload = $5::jsonb
		WHERE scope_kind = $6 AND scope_id = $7 AND id = $8 AND revision = $9`,
		turn.Status, turn.Revision, turn.LeaseOwner, turn.LeaseExpiresAt, string(encoded), turn.Scope.Kind, turn.Scope.ID,
		turn.ID, expected)
	return err
}

// insertRemoteStepRowTx inserts the row of a step after the Run's last one;
// no other step of the Run may be running.
func (s *Store) insertRemoteStepRowTx(ctx context.Context, tx *sql.Tx, turn *models.AgentTurn) error {
	var last int64
	var running int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence), 0), COUNT(*) FILTER (WHERE status = $4) FROM `+s.table("agent_turns")+`
		WHERE scope_kind = $1 AND scope_id = $2 AND run_id = $3`, turn.Scope.Kind, turn.Scope.ID, turn.RunID,
		models.AgentTurnStatusRunning).Scan(&last, &running); err != nil {
		return err
	}
	if running > 0 {
		return models.ErrActiveTurnExists
	}
	if turn.Sequence != last+1 {
		return models.ErrRevisionConflict
	}
	return s.insertPostgresAgentTurnTx(ctx, tx, turn)
}
