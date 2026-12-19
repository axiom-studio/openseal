package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/internal/sqlstore"
	_ "github.com/lib/pq"
)

const defaultPostgresSchema = "openseal"

const (
	defaultPostgresMaxOpenConnections        = 16
	defaultPostgresMaxIdleConnections        = 4
	defaultPostgresConnectionLifetime        = 30 * time.Minute
	defaultPostgresConnectionIdleTime        = 5 * time.Minute
	defaultPostgresMigrationLockTimeout      = 20 * time.Second
	defaultPostgresMigrationLockPollInterval = 100 * time.Millisecond
)

var postgresIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

var ErrMigrationLockTimeout = errors.New("PostgreSQL migration lock wait timed out")

type MigrationPhase string

const (
	MigrationWaiting  MigrationPhase = "waiting"
	MigrationAcquired MigrationPhase = "acquired"
	MigrationCurrent  MigrationPhase = "current"
	MigrationComplete MigrationPhase = "complete"
	MigrationTimeout  MigrationPhase = "timeout"
)

// MigrationEvent is a credential-free lifecycle projection suitable
// for host logs and metrics. It intentionally excludes the DSN and schema.
type MigrationEvent struct {
	Phase         MigrationPhase
	WaitDuration  time.Duration
	TotalDuration time.Duration
	SchemaVersion int64
}

type MigrationObserver func(MigrationEvent)

type MigrationStats struct {
	WaitDuration  time.Duration
	TotalDuration time.Duration
	SchemaVersion int64
}

type Option func(*postgresStoreConfig) error

type postgresStoreConfig struct {
	schema                    string
	pool                      PoolConfig
	migrationLockTimeout      time.Duration
	migrationLockPollInterval time.Duration
	migrationObserver         MigrationObserver
}

// PoolConfig bounds the process-local database/sql pool. OpenSeal
// starts several durable worker families, so an explicit pool budget is a
// correctness requirement during rolling deploys rather than a tuning hint.
type PoolConfig struct {
	MaxOpenConnections int
	MaxIdleConnections int
	ConnectionLifetime time.Duration
	ConnectionIdleTime time.Duration
}

func DefaultPoolConfig() PoolConfig {
	return PoolConfig{
		MaxOpenConnections: defaultPostgresMaxOpenConnections,
		MaxIdleConnections: defaultPostgresMaxIdleConnections,
		ConnectionLifetime: defaultPostgresConnectionLifetime,
		ConnectionIdleTime: defaultPostgresConnectionIdleTime,
	}
}

func (c PoolConfig) validate() error {
	if c.MaxOpenConnections <= 0 || c.MaxOpenConnections > 1024 {
		return errors.New("PostgreSQL max open connections must be between 1 and 1024")
	}
	if c.MaxIdleConnections < 0 || c.MaxIdleConnections > c.MaxOpenConnections {
		return errors.New("PostgreSQL max idle connections must be between zero and max open connections")
	}
	if c.ConnectionLifetime < 0 || c.ConnectionIdleTime < 0 {
		return errors.New("PostgreSQL connection lifetime and idle time cannot be negative")
	}
	return nil
}

// WithPool applies a validated process-local connection budget.
func WithPool(pool PoolConfig) Option {
	return func(config *postgresStoreConfig) error {
		if err := pool.validate(); err != nil {
			return err
		}
		config.pool = pool
		return nil
	}
}

// PoolStats is a credential-free operational projection of the
// database/sql pool. Hosts can export it through their metrics system without
// exposing DSNs, queries, tenant identifiers, or other private state.
type PoolStats struct {
	MaxOpenConnections int
	OpenConnections    int
	InUseConnections   int
	IdleConnections    int
	WaitCount          int64
	WaitDuration       time.Duration
	MaxIdleClosed      int64
	MaxIdleTimeClosed  int64
	MaxLifetimeClosed  int64
}

// WithSchema isolates OpenSeal tables in a validated PostgreSQL schema.
func WithSchema(schema string) Option {
	return func(config *postgresStoreConfig) error {
		schema = strings.TrimSpace(schema)
		if !postgresIdentifier.MatchString(schema) {
			return errors.New("PostgreSQL schema must be a lowercase SQL identifier")
		}
		config.schema = schema
		return nil
	}
}

// WithMigrationLock bounds database-native migration leadership
// election. Every process opening the same schema waits on the same PostgreSQL
// advisory lock, so only one process can execute DDL at a time.
func WithMigrationLock(timeout, pollInterval time.Duration) Option {
	return func(config *postgresStoreConfig) error {
		if timeout <= 0 || timeout > 10*time.Minute {
			return errors.New("PostgreSQL migration lock timeout must be between zero and ten minutes")
		}
		if pollInterval <= 0 || pollInterval > timeout {
			return errors.New("PostgreSQL migration lock poll interval must be positive and no greater than the timeout")
		}
		config.migrationLockTimeout = timeout
		config.migrationLockPollInterval = pollInterval
		return nil
	}
}

// WithMigrationObserver projects migration leadership without making
// a logging or telemetry implementation part of the OpenSeal kernel.
func WithMigrationObserver(observer MigrationObserver) Option {
	return func(config *postgresStoreConfig) error {
		config.migrationObserver = observer
		return nil
	}
}

// Store is the shared, horizontally safe OpenSeal persistence adapter.
// Additional kernel contracts are implemented on this type in focused slices.
type Store struct {
	db                        *sql.DB
	schema                    string
	workCommitted             chan struct{}
	migrationLockTimeout      time.Duration
	migrationLockPollInterval time.Duration
	migrationObserver         MigrationObserver
	migrationMu               sync.RWMutex
	migrationStats            MigrationStats
}

var _ models.KernelStore = (*Store)(nil)

// New opens PostgreSQL and applies OpenSeal's versioned schema.
func New(ctx context.Context, dsn string, options ...Option) (*Store, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("PostgreSQL DSN is required")
	}
	config := postgresStoreConfig{
		schema: defaultPostgresSchema, pool: DefaultPoolConfig(),
		migrationLockTimeout:      defaultPostgresMigrationLockTimeout,
		migrationLockPollInterval: defaultPostgresMigrationLockPollInterval,
	}
	for _, option := range options {
		if option == nil {
			continue
		}
		if err := option(&config); err != nil {
			return nil, err
		}
	}
	workCommitted := make(chan struct{}, 1)
	store := &Store{
		schema: config.schema, workCommitted: workCommitted,
		migrationLockTimeout:      config.migrationLockTimeout,
		migrationLockPollInterval: config.migrationLockPollInterval,
		migrationObserver:         config.migrationObserver,
	}
	db, err := openObservedPostgres(dsn, store.noteWorkCommitted)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL: %w", err)
	}
	db.SetMaxOpenConns(config.pool.MaxOpenConnections)
	db.SetMaxIdleConns(config.pool.MaxIdleConnections)
	db.SetConnMaxLifetime(config.pool.ConnectionLifetime)
	db.SetConnMaxIdleTime(config.pool.ConnectionIdleTime)
	store.db = db
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect PostgreSQL: %w", err)
	}
	if err := store.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate PostgreSQL: %w", err)
	}
	return store, nil
}

func (s *Store) MigrationStats() MigrationStats {
	if s == nil {
		return MigrationStats{}
	}
	s.migrationMu.RLock()
	defer s.migrationMu.RUnlock()
	return s.migrationStats
}

func (s *Store) PoolStats() PoolStats {
	if s == nil || s.db == nil {
		return PoolStats{}
	}
	stats := s.db.Stats()
	return PoolStats{
		MaxOpenConnections: stats.MaxOpenConnections,
		OpenConnections:    stats.OpenConnections,
		InUseConnections:   stats.InUse,
		IdleConnections:    stats.Idle,
		WaitCount:          stats.WaitCount,
		WaitDuration:       stats.WaitDuration,
		MaxIdleClosed:      stats.MaxIdleClosed,
		MaxIdleTimeClosed:  stats.MaxIdleTimeClosed,
		MaxLifetimeClosed:  stats.MaxLifetimeClosed,
	}
}

func (s *Store) migrate(ctx context.Context) error {
	startedAt := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	waitDuration, err := s.acquireMigrationLock(ctx, tx)
	if err != nil {
		return err
	}
	current, currentSchemaVersion, err := s.postgresSchemaCurrent(ctx, tx)
	if err != nil {
		return err
	}
	if current {
		if err := tx.Commit(); err != nil {
			return err
		}
		s.recordMigrationOutcome(MigrationCurrent, MigrationStats{
			WaitDuration: waitDuration, TotalDuration: time.Since(startedAt), SchemaVersion: currentSchemaVersion,
		})
		return nil
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS `+s.quotedSchema()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS `+s.table("schema_migrations")+` (
			version BIGINT PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+s.table("schema_migrations")+` (version, name) VALUES (1, 'initial kernel schema') ON CONFLICT (version) DO NOTHING`); err != nil {
		return err
	}
	if err := s.migratePortfolio(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateActivityAndTurns(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateAgentAndSkillControlPlane(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateSkillSourceArtifacts(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateAgentDefinitionCompilations(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateTeamControlPlane(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateActions(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateSkillUpgradeDrain(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateSkillRuntimeMaintenance(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateRunSkillDependencies(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateActionCredentialLeaseRedemptions(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateActivityFeed(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateActivityProjectionRepair(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateCollaboration(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateArtifacts(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateRunDependencies(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateConversations(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateExternalConversations(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateExternalConversationIngressRoutes(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateExternalConversationGateways(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateSkillBindingLifecycleRepair(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateSourceQualifiedSkillVariants(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateExternalOperationReceipts(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateRunbookActivations(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateCallbackRegistry(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateTerminalActivityLookup(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateTerminalRunScan(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateCallbackWorker(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateEmbedInstallations(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateConversationRunLookup(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateSkillSetupRequests(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateWorkspaceSearch(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateExternalConversationGatewayAuthority(ctx, tx); err != nil {
		return fmt.Errorf("conversation gateway authority migration: %w", err)
	}
	if err := s.migrateRunTerminalReporting(ctx, tx); err != nil {
		return fmt.Errorf("terminal run reporting migration: %w", err)
	}
	if err := s.migrateDependencyReconciliation(ctx, tx); err != nil {
		return fmt.Errorf("dependency reconciliation migration: %w", err)
	}
	if err := s.migrateConversationTasks(ctx, tx); err != nil {
		return fmt.Errorf("conversation tasks migration: %w", err)
	}
	if err := s.migrateConversationTaskContinuations(ctx, tx); err != nil {
		return fmt.Errorf("conversation task continuations migration: %w", err)
	}
	if err := s.migrateTerminalConversationFailures(ctx, tx); err != nil {
		return fmt.Errorf("terminal conversation failure reporting migration: %w", err)
	}
	if err := s.migrateSkillBindingTombstones(ctx, tx); err != nil {
		return fmt.Errorf("Skill binding tombstone migration: %w", err)
	}
	if err := s.migrateConversationApprovalMode(ctx, tx); err != nil {
		return fmt.Errorf("conversation approval mode migration: %w", err)
	}
	if err := s.migrateWorkSignals(ctx, tx); err != nil {
		return fmt.Errorf("work signal migration: %w", err)
	}
	if err := s.migrateWorkOutbox(ctx, tx); err != nil {
		return fmt.Errorf("work outbox migration: %w", err)
	}
	if err := s.migrateSurfaceInteractions(ctx, tx); err != nil {
		return fmt.Errorf("surface interaction migration: %w", err)
	}
	if err := s.migrateAnswerStreamSignals(ctx, tx); err != nil {
		return fmt.Errorf("answer stream work signal migration: %w", err)
	}
	if err := s.migrateSpaces(ctx, tx); err != nil {
		return fmt.Errorf("spaces migration: %w", err)
	}
	if err := s.migrateConversationReactions(ctx, tx); err != nil {
		return fmt.Errorf("conversation reaction migration: %w", err)
	}
	if err := s.migrateTeamRouting(ctx, tx); err != nil {
		return fmt.Errorf("Team routing migration: %w", err)
	}
	if err := s.migrateDeploymentIdentities(ctx, tx); err != nil {
		return fmt.Errorf("deployment identity migration: %w", err)
	}
	if err := s.migrateTeamSkillGrantRemoval(ctx, tx); err != nil {
		return fmt.Errorf("Team Skill grant removal migration: %w", err)
	}
	if err := s.migrateInteractionUmbrellas(ctx, tx); err != nil {
		return fmt.Errorf("interaction umbrella migration: %w", err)
	}
	if err := s.migrateChannelUmbrellas(ctx, tx); err != nil {
		return fmt.Errorf("channel umbrella migration: %w", err)
	}
	if err := s.migrateConnectOnce(ctx, tx); err != nil {
		return fmt.Errorf("connect once migration: %w", err)
	}
	if err := s.migrateAgentSessionLog(ctx, tx); err != nil {
		return fmt.Errorf("agent session log migration: %w", err)
	}
	if err := s.migrateAgentBuilder(ctx, tx); err != nil {
		return fmt.Errorf("agent builder migration: %w", err)
	}
	if err := s.migrateRemoveKernelProjects(ctx, tx); err != nil {
		return fmt.Errorf("kernel Project removal migration: %w", err)
	}
	if err := s.migrateDefaultSpace(ctx, tx); err != nil {
		return fmt.Errorf("Default space migration: %w", err)
	}
	if err := s.migrateRemoveEventSources(ctx, tx); err != nil {
		return fmt.Errorf("event source removal migration: %w", err)
	}
	if err := s.migrateRoutineEvents(ctx, tx); err != nil {
		return fmt.Errorf("routine events migration: %w", err)
	}
	if err := s.migrateRemoveEventWaits(ctx, tx); err != nil {
		return fmt.Errorf("event wait removal migration: %w", err)
	}
	if err := s.migrateAgentBuilderDrafts(ctx, tx); err != nil {
		return fmt.Errorf("agent builder draft migration: %w", err)
	}
	if err := s.migrateArtifactWorkingFiles(ctx, tx); err != nil {
		return fmt.Errorf("artifact working files migration: %w", err)
	}
	if err := s.migrateSpaceAccess(ctx, tx); err != nil {
		return fmt.Errorf("space access migration: %w", err)
	}
	if err := s.migrateTeamMembers(ctx, tx); err != nil {
		return fmt.Errorf("team members migration: %w", err)
	}
	if err := s.migrateOwnerDefaultSpace(ctx, tx); err != nil {
		return fmt.Errorf("owner default space migration: %w", err)
	}
	if err := s.migrateOpenSystemSpaces(ctx, tx); err != nil {
		return fmt.Errorf("open system spaces migration: %w", err)
	}
	if err := s.migrateCompletionReviewRemoval(ctx, tx); err != nil {
		return fmt.Errorf("completion review removal migration: %w", err)
	}
	if err := s.migrateServiceConnections(ctx, tx); err != nil {
		return fmt.Errorf("service connection migration: %w", err)
	}
	if err := s.migrateRemoveCredentialRequests(ctx, tx); err != nil {
		return fmt.Errorf("credential request removal migration: %w", err)
	}
	if err := s.migrateCallSessions(ctx, tx); err != nil {
		return fmt.Errorf("call session migration: %w", err)
	}
	if err := s.migrateActionSwitches(ctx, tx); err != nil {
		return fmt.Errorf("action switches migration: %w", err)
	}
	if err := s.migrateRemoveChannelMessageRevisions(ctx, tx); err != nil {
		return fmt.Errorf("channel message revision removal migration: %w", err)
	}
	var schemaVersion int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM `+s.table("schema_migrations")).Scan(&schemaVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recordMigrationOutcome(MigrationComplete, MigrationStats{
		WaitDuration: waitDuration, TotalDuration: time.Since(startedAt), SchemaVersion: schemaVersion,
	})
	return nil
}

func (s *Store) postgresMigrationApplied(ctx context.Context, query sqlstore.RowQuerier, version int64) (bool, error) {
	var applied bool
	err := query.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM `+s.table("schema_migrations")+` WHERE version = $1
	)`, version).Scan(&applied)
	return applied, err
}

// postgresSchemaCurrent verifies the complete supported migration ledger
// while the caller holds migration leadership. A highest-version-only check
// could hide a partially restored or manually damaged ledger.
// Retired migrations are left out: 34 (Objective run templates) went with
// the runbook-only execution contract; 13, 29, 30 and 31 (workforce
// change sets, sensitive authoring prompts, legacy agent-definition
// hardening, activation continuations) with the change-set layer; and 14,
// 16, 18, 23, 36, 37 and 55 (Projects, source monitors, outreach, Project
// activity, the Project contract, Project run refs, Project Skill
// references) with kernel Projects; 20 and 22 (event source checkpoints,
// subscriptions and health) with the Runbook event router; 62 and 89
// (credential requests and their types) with request_credential; 94
// (channel message revisions) with Reflex Live's turns. Older databases may
// retain them; fresh databases omit them.
func (s *Store) postgresSchemaCurrent(ctx context.Context, query sqlstore.RowQuerier) (bool, int64, error) {
	var relation sql.NullString
	if err := query.QueryRowContext(ctx, `SELECT to_regclass($1)`, s.schema+".schema_migrations").Scan(&relation); err != nil {
		return false, 0, err
	}
	if !relation.Valid {
		return false, 0, nil
	}
	var knownVersions, schemaVersion int64
	if err := query.QueryRowContext(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE version BETWEEN 1 AND $1 AND version NOT IN (13, 14, 16, 18, 20, 22, 23, 29, 30, 31, 34, 36, 37, 47, 49, 51, 55, 62, 89, 94)),
			COALESCE(MAX(version), 0)
		FROM `+s.table("schema_migrations"), currentPostgresSchemaVersion).Scan(&knownVersions, &schemaVersion); err != nil {
		return false, 0, err
	}
	return knownVersions == currentPostgresSchemaVersion-20, schemaVersion, nil
}

func (s *Store) recordMigrationOutcome(phase MigrationPhase, stats MigrationStats) {
	s.migrationMu.Lock()
	s.migrationStats = stats
	s.migrationMu.Unlock()
	s.observeMigration(MigrationEvent{
		Phase: phase, WaitDuration: stats.WaitDuration, TotalDuration: stats.TotalDuration, SchemaVersion: stats.SchemaVersion,
	})
}

func (s *Store) acquireMigrationLock(ctx context.Context, tx *sql.Tx) (time.Duration, error) {
	startedAt := time.Now()
	lockContext, cancel := context.WithTimeout(ctx, s.migrationLockTimeout)
	defer cancel()
	waitingReported := false
	for {
		var acquired bool
		if err := tx.QueryRowContext(lockContext, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, "openseal:migrate:"+s.schema).Scan(&acquired); err != nil {
			if errors.Is(lockContext.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				waited := time.Since(startedAt)
				s.observeMigration(MigrationEvent{Phase: MigrationTimeout, WaitDuration: waited})
				return waited, fmt.Errorf("%w after %s", ErrMigrationLockTimeout, waited.Round(time.Millisecond))
			}
			return time.Since(startedAt), err
		}
		if acquired {
			waited := time.Since(startedAt)
			s.observeMigration(MigrationEvent{Phase: MigrationAcquired, WaitDuration: waited})
			return waited, nil
		}
		if !waitingReported {
			waitingReported = true
			s.observeMigration(MigrationEvent{Phase: MigrationWaiting})
		}
		timer := time.NewTimer(s.migrationLockPollInterval)
		select {
		case <-lockContext.Done():
			if !timer.Stop() {
				<-timer.C
			}
			waited := time.Since(startedAt)
			if errors.Is(lockContext.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				s.observeMigration(MigrationEvent{Phase: MigrationTimeout, WaitDuration: waited})
				return waited, fmt.Errorf("%w after %s", ErrMigrationLockTimeout, waited.Round(time.Millisecond))
			}
			return waited, lockContext.Err()
		case <-timer.C:
		}
	}
}

func (s *Store) observeMigration(event MigrationEvent) {
	if s == nil || s.migrationObserver == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		s.migrationObserver(event)
	}()
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) quotedSchema() string { return `"` + s.schema + `"` }

func (s *Store) table(name string) string { return s.quotedSchema() + `.` + `"` + name + `"` }
