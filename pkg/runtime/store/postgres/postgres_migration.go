package postgres

import (
	"context"
	"errors"
	"fmt"
)

const currentPostgresSchemaVersion int64 = 94

// PostgresSchemaVersion returns the highest applied OpenSeal migration.
func (s *Store) PostgresSchemaVersion(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("PostgreSQL store is not configured")
	}
	var version int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM `+s.table("schema_migrations")).Scan(&version); err != nil {
		return 0, err
	}
	return version, nil
}

// RollbackPostgresMigrations removes schema objects introduced after target.
// It is intentionally explicit and primarily intended for controlled release
// rollback and isolated migration verification.
func (s *Store) RollbackPostgresMigrations(ctx context.Context, target int64) error {
	if target < 0 || target > currentPostgresSchemaVersion {
		return fmt.Errorf("PostgreSQL migration target must be between 0 and %d", currentPostgresSchemaVersion)
	}
	if s == nil || s.db == nil {
		return errors.New("PostgreSQL store is not configured")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.acquireMigrationLock(ctx, tx); err != nil {
		return err
	}
	// Rolling back 94 drops the revision of messages changed in place.
	// Rolling back 93 keeps action switches on person connections.
	// Rolling back 92 drops the call sessions and call turns.
	// Rolling back 91 does not restore credential requests.
	// Rolling back 90 drops the service connections.
	// Rolling back 88 does not restore Team completion review.
	// Rolling back 87 makes the spaces no person owns "owner" again.
	// Rolling back 86 leaves one default space per scope, the oldest.
	// Rolling back 85 gives every Team member a role slot of its own.
	// Rolling back 84 loses each space's access and the people added to it.
	// Rolling back 81 does not restore event waits; rolling back 80 keeps the two event index columns of
	// runbook_activations; rolling back 79 does not restore event sources; rolling back 78 keeps
	// the Default space ids; rolling back 77 does not restore kernel Projects;
	// rolling back 76 drops the cutover drafts and does not restore the
	// retired workforce change sets.
	down := map[int64][]string{
		92: {"call_turns", "call_sessions"},
		90: {"service_connections"},
		80: routineEventsTables,
		76: {"agent_builder_cutover_drafts"},
		75: {"agent_session_entries", "agent_sessions"},
		70: {"deployment_identities"},
		68: {"conversation_reaction_events", "conversation_message_reactions"},
		65: {"surface_interactions"},
		60: {"skill_binding_tombstones"},
		57: {"conversation_tasks", "conversation_active_runs"},
		54: {"run_skill_dependencies"},
		53: {"skill_runtime_maintenance"},
		50: {"run_terminal_reports"},
		45: {"skill_setup_requests"},
		43: {"embed_sessions", "embed_installations"},
		39: {"callback_events", "callback_registrations"},
		35: {"runbook_activations"},
		28: {"external_conversation_gateways"},
		26: {"external_conversation_deliveries", "external_message_mappings", "external_participant_mappings", "external_conversation_mappings", "external_conversation_inbox", "external_conversation_endpoints"},
		21: {"action_credential_lease_redemptions"},
		17: {"skill_source_artifact_references", "skill_source_artifacts"},
		15: {"agent_definition_compilations"},
		12: {"team_definition_amendments"},
		11: {"team_definition_activations", "team_deployments", "team_definitions"},
		10: {"conversation_presence", "conversation_cursors", "participation_rounds", "channel_messages", "conversations"},
		9:  {"run_dependencies", "run_dependency_groups"},
		8:  {"artifacts"},
		7:  {"agent_requests"},
		5:  {"approval_checkpoints", "action_calls"},
		4:  {"skill_bindings", "skill_definitions", "agent_definition_amendments", "agent_definition_activations", "agent_deployments", "agent_definitions"},
		3:  {"agent_turns", "run_activity"},
		2:  {"agent_runs", "objectives"},
	}
	for version := currentPostgresSchemaVersion; version > target; version-- {
		if version == channelMessageRevisionMigrationVersion {
			if err := s.rollbackChannelMessageRevisions(ctx, tx); err != nil {
				return err
			}
		}
		if version == completionReviewRemovalMigrationVersion {
			if err := s.rollbackCompletionReviewRemoval(ctx, tx); err != nil {
				return err
			}
		}
		if version == openSystemSpacesMigrationVersion {
			if err := s.rollbackOpenSystemSpaces(ctx, tx); err != nil {
				return err
			}
		}
		if version == ownerDefaultSpaceMigrationVersion {
			if err := s.rollbackOwnerDefaultSpace(ctx, tx); err != nil {
				return err
			}
		}
		if version == teamMembersMigrationVersion {
			if err := s.rollbackTeamMembers(ctx, tx); err != nil {
				return err
			}
		}
		if version == spaceAccessMigrationVersion {
			if err := s.rollbackSpaceAccess(ctx, tx); err != nil {
				return err
			}
		}
		if version == artifactWorkingFilesMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+s.table("artifact_working_files")); err != nil {
				return err
			}
		}
		if version == agentBuilderDraftMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("conversations_builder_draft_idx")+`;
				ALTER TABLE `+s.table("conversations")+` DROP COLUMN IF EXISTS builder_draft_requester`); err != nil {
				return err
			}
		}
		if version == routineEventsMigrationVersion {
			if err := s.rollbackRoutineEvents(ctx, tx); err != nil {
				return err
			}
		}
		if version == teamRoutingMigrationVersion {
			if err := s.rollbackTeamRouting(ctx, tx); err != nil {
				return err
			}
		}
		if version == spacesMigrationVersion {
			if err := s.rollbackSpaces(ctx, tx); err != nil {
				return err
			}
		}
		if version == answerStreamSignalMigrationVersion {
			if err := s.rollbackAnswerStreamSignals(ctx, tx); err != nil {
				return err
			}
		}
		if version == workOutboxMigrationVersion {
			if err := s.rollbackWorkOutbox(ctx, tx); err != nil {
				return err
			}
		}
		if version == workSignalMigrationVersion {
			if err := s.rollbackWorkSignals(ctx, tx); err != nil {
				return err
			}
		}
		if version == conversationApprovalModeMigrationVersion {
			if err := s.rollbackConversationApprovalMode(ctx, tx); err != nil {
				return err
			}
		}
		if version == terminalConversationFailureMigrationVersion {
			if err := s.rollbackTerminalConversationFailures(ctx, tx); err != nil {
				return err
			}
		}
		if version == conversationTaskContinuationMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("agent_runs_conversation_task_due_idx")); err != nil {
				return err
			}
		}
		if version == conversationTaskMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS project_conversation_task_status ON `+s.table("agent_runs")+`; DROP FUNCTION IF EXISTS `+s.table("project_conversation_task_status")+`(); DROP TRIGGER IF EXISTS project_conversation_active_runs ON `+s.table("agent_runs")+`; DROP FUNCTION IF EXISTS `+s.table("project_conversation_active_runs")+`(); DROP INDEX IF EXISTS `+s.table("agent_runs_conversation_roots_idx")+`; DROP INDEX IF EXISTS `+s.table("agent_runs_conversation_active_children_idx")); err != nil {
				return err
			}
			for _, index := range []string{"agent_runs_conversation_foreground_key_idx", "agent_runs_conversation_foreground_thread_idx"} {
				if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table(index)); err != nil {
					return err
				}
			}
		}
		if version == dependencyReconciliationMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("run_dependency_groups_waiting_page_idx")); err != nil {
				return err
			}
		}
		if version == runSkillDependencyMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS project_run_skill_dependencies ON `+s.table("agent_runs")+`; DROP FUNCTION IF EXISTS `+s.table("project_run_skill_dependencies")+`(); DROP INDEX IF EXISTS `+s.table("agent_runs_legacy_skill_dependency_page")); err != nil {
				return err
			}
		}
		if version == skillRuntimeMaintenanceMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS fence_skill_runtime_maintenance ON `+s.table("action_calls")+`; DROP FUNCTION IF EXISTS `+s.table("fence_skill_runtime_maintenance")+`(); DROP INDEX IF EXISTS `+s.table("skill_bindings_maintenance_page")+`; DROP INDEX IF EXISTS `+s.table("agent_runs_skill_maintenance_wait")); err != nil {
				return err
			}
		}
		if version == skillUpgradeDrainMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS project_skill_action_runtime_metadata ON `+s.table("action_calls")+`;
				DROP FUNCTION IF EXISTS `+s.table("project_skill_action_runtime_metadata")+`()`); err != nil {
				return err
			}
			for _, name := range []string{"action_calls_skill_runtime_active", "action_calls_skill_binding_active", "action_calls_skill_run_receipt", "agent_runs_skill_runtime_active"} {
				if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table(name)); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `ALTER TABLE `+s.table("action_calls")+`
				DROP COLUMN IF EXISTS deployment_id, DROP COLUMN IF EXISTS binding_id,
				DROP COLUMN IF EXISTS binding_revision, DROP COLUMN IF EXISTS skill_id,
				DROP COLUMN IF EXISTS skill_version`); err != nil {
				return err
			}
		}
		if version == 50 {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS agent_runs_terminal_reporting ON `+s.table("agent_runs")+`;
				DROP FUNCTION IF EXISTS `+s.table("enqueue_run_terminal_report")+`()`); err != nil {
				return err
			}
		}
		if version == 46 {
			for _, name := range []string{"conversations_search_idx", "channel_messages_search_idx", "artifacts_search_idx", "agent_runs_search_idx"} {
				if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table(name)); err != nil {
					return err
				}
			}
		}
		if version == conversationRunLookupMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("agent_runs_concurrency_idx")); err != nil {
				return err
			}
		}
		if version == callbackWorkerMigrationVersion {
			if _, err := tx.ExecContext(ctx, `
				DROP INDEX IF EXISTS `+s.table("callback_events_dispatch_idx")+`;
				ALTER TABLE `+s.table("callback_events")+`
					DROP COLUMN IF EXISTS available_at,
					DROP COLUMN IF EXISTS lease_owner,
					DROP COLUMN IF EXISTS lease_expires_at,
					DROP COLUMN IF EXISTS attempts
			`); err != nil {
				return err
			}
		}
		if version == terminalRunScanMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("agent_runs_terminal_scan_idx")); err != nil {
				return err
			}
		}
		if version == terminalActivityLookupMigrationVersion {
			if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.table("run_activity_terminal_lookup_idx")); err != nil {
				return err
			}
		}
		if version == externalOperationReceiptMigrationVersion {
			if _, err := tx.ExecContext(ctx, `
				DROP INDEX IF EXISTS `+s.table("action_calls_external_operation_idx")+`;
				ALTER TABLE `+s.table("action_calls")+` DROP COLUMN IF EXISTS external_operation_digest
			`); err != nil {
				return err
			}
		}
		if version == externalConversationIngressRouteMigrationVersion {
			if _, err := tx.ExecContext(ctx, `
				DROP INDEX IF EXISTS `+s.table("external_conversation_endpoints_ingress_route_idx")+`;
				ALTER TABLE `+s.table("external_conversation_endpoints")+` DROP COLUMN IF EXISTS ingress_route
			`); err != nil {
				return err
			}
		}
		if version == 19 {
			var hasCollisions bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM `+s.table("skill_definitions")+` GROUP BY id, version HAVING COUNT(*) > 1
			)`).Scan(&hasCollisions); err != nil {
				return err
			}
			if hasCollisions {
				return errors.New("cannot roll back source-qualified Skill variants while publisher-colliding definitions exist")
			}
			if _, err := tx.ExecContext(ctx, `
				ALTER TABLE `+s.table("skill_definitions")+` DROP CONSTRAINT IF EXISTS skill_definitions_pkey;
				ALTER TABLE `+s.table("skill_definitions")+` ADD PRIMARY KEY (id, version);
				ALTER TABLE `+s.table("skill_definitions")+` DROP COLUMN IF EXISTS source_identity;
				ALTER TABLE `+s.table("skill_bindings")+` DROP COLUMN IF EXISTS source_identity;
			`); err != nil {
				return err
			}
		}
		if version == 6 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE `+s.table("run_activity")+`
				DROP COLUMN IF EXISTS agent_id,
				DROP COLUMN IF EXISTS objective_id,
				DROP COLUMN IF EXISTS team_id,
				DROP COLUMN IF EXISTS severity,
				DROP COLUMN IF EXISTS visibility`); err != nil {
				return err
			}
		}
		for _, table := range down[version] {
			if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+s.table(table)+` CASCADE`); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+s.table("schema_migrations")+` WHERE version = $1`, version); err != nil {
			return err
		}
	}
	if target == 0 {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+s.table("schema_migrations")+` CASCADE`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
