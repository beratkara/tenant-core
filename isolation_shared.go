package tenantcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/beratkara/tenant-core/internal/pool"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/schema"
	"go.laravel.com/session"
	"go.laravel.com/web"
)

const sharedSessionsTable = "tenant_core_sessions"

// postgresGUCPattern matches a qualified session variable name such as "app.current_tenant".
var postgresGUCPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)?$`)

// qualifiedPostgresGUC requires a dot-qualified GUC specifically when using PostgreSQL SET.
var qualifiedPostgresGUC = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\.[a-zA-Z_][a-zA-Z0-9_]*$`)

func (SharedSchema) Mode() IsolationMode {
	return ModeSharedSchema
}

func (spec SharedSchema) build(manager *Manager) (isolator, error) {
	column := cmp.Or(spec.Column, defaultTenantColumn)
	if err := ValidateIdentifier(column); err != nil {
		return nil, fmt.Errorf("tenant-core: invalid SharedSchema Column %q: %w", column, err)
	}

	for _, table := range spec.PurgeTables {
		if err := ValidateIdentifier(table); err != nil {
			return nil, fmt.Errorf("tenant-core: invalid PurgeTables entry %q: %w", table, err)
		}
	}

	useSessionRLS := spec.PostgresRLS || spec.SessionRLS
	sessionVar := cmp.Or(spec.SessionVariable, defaultRLSSessionParam)

	if spec.PostgresRLS && !qualifiedPostgresGUC.MatchString(sessionVar) {
		return nil, fmt.Errorf("tenant-core: invalid PostgreSQL SessionVariable %q (expected namespace.name)", sessionVar)
	}
	if useSessionRLS && !postgresGUCPattern.MatchString(sessionVar) {
		return nil, fmt.Errorf("tenant-core: invalid SessionVariable %q", sessionVar)
	}

	var pools *pool.Cache
	if useSessionRLS {
		maxPools := cmp.Or(spec.MaxPools, defaultMaxPools)
		if maxPools < 1 {
			return nil, errors.New("tenant-core: SharedSchema with session RLS requires MaxPools >= 1")
		}
		pools = pool.New(maxPools, ErrPoolBusy, ErrClosed)
	}

	cfg := spec
	cfg.PurgeTables = slices.Clone(cfg.PurgeTables)

	return &sharedIsolator{
		manager:    manager,
		cfg:        cfg,
		column:     column,
		sessionVar: sessionVar,
		rlsPools:   pools,
	}, nil
}

type sharedIsolator struct {
	manager    *Manager
	cfg        SharedSchema
	column     string
	sessionVar string
	rlsPools   *pool.Cache

	sharedMu   sync.Mutex
	sharedConn *db.DB
	closed     bool
}

var sharedSessionMigration = db.Migration{
	Name: "2026_12_03_000003_tenant_core_shared_sessions",
	Run: func(ctx context.Context) error {
		return schema.Create(ctx, sharedSessionsTable, func(t *schema.Blueprint) {
			t.String("id").Length(191).Primary()
			t.String("tenant_id").Length(63).Index()
			t.LongText("payload")
			t.Timestamp("last_activity").Index()
		})
	},
}

func (*sharedIsolator) mode() IsolationMode {
	return ModeSharedSchema
}

func (s *sharedIsolator) tenantColumn() string {
	return s.column
}

func (s *sharedIsolator) validateWithApp(_ *config.Config, drivers []db.Driver) error {
	if (s.cfg.Database != nil || s.rlsPools != nil) && len(drivers) == 0 {
		return errors.New("tenant-core: SharedSchema with dedicated Database or session RLS requires Config.Drivers")
	}
	if s.rlsPools != nil && s.cfg.Database == nil {
		if baseCfg, err := s.manager.defaultDBConfig(); err == nil {
			engine, _, err := s.manager.adapterForURL(baseCfg.URL)
			if err != nil {
				return err
			}
			if _, err := engine.ConfigureSessionTenant(baseCfg, s.sessionVar, "tenant-core-check"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *sharedIsolator) registerMigrations(r *laravel.Registrar, migrations []db.Migration) {
	if s.cfg.Database == nil {
		r.Migrations(sharedSessionMigration)
		r.Migrations(migrations...)
	}
}

func (s *sharedIsolator) allSharedMigrations() []db.Migration {
	return append([]db.Migration{sharedSessionMigration}, s.manager.config.Migrations...)
}

func (s *sharedIsolator) resolveSharedPool(central context.Context) (*db.DB, error) {
	if s.cfg.Database == nil {
		return db.From(central), nil
	}

	s.sharedMu.Lock()
	defer s.sharedMu.Unlock()

	if s.closed {
		return nil, ErrClosed
	}
	if s.sharedConn != nil {
		return s.sharedConn, nil
	}

	dbCfg, err := s.cfg.Database(central)
	if err != nil {
		return nil, err
	}
	conn, err := s.manager.openConfiguredPool(central, dbCfg)
	if err != nil {
		return nil, err
	}
	s.sharedConn = conn
	return conn, nil
}

func (s *sharedIsolator) provision(central context.Context, _ Tenant) error {
	if s.cfg.Database != nil {
		conn, err := s.resolveSharedPool(central)
		if err != nil {
			return err
		}
		migrator := db.Migrator{
			DB:         conn,
			Migrations: s.allSharedMigrations(),
		}
		if _, err := migrator.Migrate(central); err != nil {
			return err
		}
	}
	return nil
}

func (s *sharedIsolator) deprovision(central context.Context, tenant Tenant) error {
	if s.rlsPools != nil {
		if err := s.rlsPools.Evict(tenant.ID); err != nil {
			return err
		}
	}

	conn, err := s.resolveSharedPool(central)
	if err != nil {
		return err
	}

	sharedCtx := conn.Context(central)
	return db.Transaction(sharedCtx, func(tx context.Context) error {
		hasSessions, err := schema.HasTable(tx, sharedSessionsTable)
		if err != nil {
			return err
		}
		if hasSessions {
			if _, err := db.Table(sharedSessionsTable).WhereEq("tenant_id", tenant.ID).Delete(tx); err != nil {
				return err
			}
		}

		for _, tableName := range s.cfg.PurgeTables {
			hasTbl, tblErr := schema.HasTable(tx, tableName)
			if tblErr != nil {
				return tblErr
			}
			if !hasTbl {
				continue
			}
			if _, err := db.Table(tableName).WhereEq(s.column, tenant.ID).Delete(tx); err != nil {
				return fmt.Errorf("purge table %q: %w", tableName, err)
			}
		}
		return nil
	})
}

func (s *sharedIsolator) enter(ctx context.Context, tenant Tenant, work func(context.Context) error) error {
	return enterWith(s, ctx, tenant, work)
}

// acquire leases the tenant connection and runs the bootstrappers; release
// undoes both.
func (s *sharedIsolator) acquire(ctx context.Context, tenant Tenant) (context.Context, func(), error) {
	central := Central(ctx)
	centralConn := db.From(central)

	if s.rlsPools != nil {
		pool, release, err := s.rlsPools.Acquire(ctx, tenant.ID, func() (*db.DB, error) {
			var baseCfg db.Config
			var cfgErr error
			if s.cfg.Database != nil {
				baseCfg, cfgErr = s.cfg.Database(central)
			} else {
				baseCfg, cfgErr = s.manager.defaultDBConfig()
			}
			if cfgErr != nil {
				return nil, cfgErr
			}

			engine, _, adErr := s.manager.adapterForURL(baseCfg.URL)
			if adErr != nil {
				return nil, adErr
			}
			rlsCfg, rlsErr := engine.ConfigureSessionTenant(baseCfg, s.sessionVar, tenant.ID)
			if rlsErr != nil {
				return nil, rlsErr
			}
			return s.manager.openConfiguredPool(central, rlsCfg)
		})
		if err != nil {
			return nil, nil, fmt.Errorf("tenant %q: %w", tenant.ID, err)
		}

		scopedCtx := withTenantScope(ctx, pool, tenant, centralConn, ModeSharedSchema, s.column)
		return s.manager.bootstrapScope(scopedCtx, tenant, release)
	}

	sharedConn, err := s.resolveSharedPool(central)
	if err != nil {
		return nil, nil, err
	}

	scopedCtx := withTenantScope(ctx, sharedConn, tenant, centralConn, ModeSharedSchema, s.column)
	return s.manager.bootstrapScope(scopedCtx, tenant, func() {})
}

func (s *sharedIsolator) migrate(central context.Context, _ Tenant) (int, error) {
	conn, err := s.resolveSharedPool(central)
	if err != nil {
		return 0, err
	}
	migrator := db.Migrator{
		DB:         conn,
		Migrations: s.allSharedMigrations(),
	}
	return migrator.Migrate(central)
}

func (s *sharedIsolator) migrateFresh(_ context.Context, _ Tenant) (int, error) {
	return 0, errors.New("tenant-core: MigrateFresh cannot be run for a single tenant in SharedSchema mode because tables are shared across all tenants")
}

func (s *sharedIsolator) migrationStatus(central context.Context, _ Tenant) ([]db.MigrationStatus, error) {
	conn, err := s.resolveSharedPool(central)
	if err != nil {
		return nil, err
	}
	migrator := db.Migrator{
		DB:         conn,
		Migrations: s.allSharedMigrations(),
	}
	statuses, err := migrator.Status(central)
	if err != nil {
		return nil, err
	}
	// Without a dedicated Database the shared tables live in the central
	// migrations table beside the application's own migrations; report only
	// the tenant migrations.
	return slices.DeleteFunc(statuses, func(st db.MigrationStatus) bool { return !st.Registered }), nil
}

func (s *sharedIsolator) sessionStore(r *web.Request) session.Store {
	tenantID, _ := Current(r)
	sessCfg := s.manager.sessionLifetime(r)
	return &sharedTenantSessionStore{
		conn:     db.From(db.Writer(r)),
		tenantID: tenantID,
		lifetime: cmp.Or(sessCfg.Lifetime, 2*time.Hour),
	}
}

func (s *sharedIsolator) pruneSessions(central context.Context, _ []Tenant) error {
	conn, err := s.resolveSharedPool(central)
	if err != nil {
		return err
	}
	sessCfg := s.manager.sessionLifetime(central)
	store := &sharedTenantSessionStore{
		conn:     conn.Writer(),
		lifetime: cmp.Or(sessCfg.Lifetime, 2*time.Hour),
	}
	return store.CollectGarbage(central)
}

func (s *sharedIsolator) evictPool(tenantID string) error {
	if s.rlsPools != nil {
		return s.rlsPools.Evict(tenantID)
	}
	return nil
}

func (s *sharedIsolator) poolStats() PoolStats {
	if s.rlsPools != nil {
		return s.rlsPools.Stats()
	}
	return PoolStats{}
}

func (s *sharedIsolator) close() error {
	var errs []error
	if s.rlsPools != nil {
		errs = append(errs, s.rlsPools.Close())
	}

	s.sharedMu.Lock()
	s.closed = true
	conn := s.sharedConn
	s.sharedConn = nil
	s.sharedMu.Unlock()

	if conn != nil {
		errs = append(errs, conn.Close())
	}
	return errors.Join(errs...)
}

type sharedTenantSessionStore struct {
	conn     *db.DB
	tenantID string
	lifetime time.Duration
}

func (s *sharedTenantSessionStore) storageKey(sessionID string) string {
	return s.tenantID + ":" + sessionID
}

func (s *sharedTenantSessionStore) Read(ctx context.Context, id string) ([]byte, error) {
	if s.tenantID == "" || id == "" {
		return nil, nil
	}

	type sessionRecord struct {
		Payload      string    `db:"payload"`
		LastActivity time.Time `db:"last_activity"`
	}

	cutoff := clockNow(ctx).Add(-s.lifetime)
	row, err := db.SelectOne[sessionRecord](
		s.conn.Within(ctx).Context(ctx),
		"select payload, last_activity from "+sharedSessionsTable+" where id = ? and tenant_id = ?",
		s.storageKey(id),
		s.tenantID,
	)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.LastActivity.Before(cutoff) {
		return nil, nil
	}
	return []byte(row.Payload), nil
}

func (s *sharedTenantSessionStore) Write(ctx context.Context, id string, payload []byte, write session.Write) error {
	if s.tenantID == "" || id == "" {
		return ErrNoTenant
	}

	key := s.storageKey(id)
	nowAt := clockNow(ctx)
	storeCtx := s.conn.Within(ctx).Context(ctx)

	if write.Existing {
		_, err := db.Table(sharedSessionsTable).
			WhereEq("id", key).
			WhereEq("tenant_id", s.tenantID).
			Update(storeCtx, db.Values{
				"payload":       string(payload),
				"last_activity": nowAt,
			})
		return err
	}

	_, err := db.Table(sharedSessionsTable).Upsert(storeCtx, []db.Values{{
		"id":            key,
		"tenant_id":     s.tenantID,
		"payload":       string(payload),
		"last_activity": nowAt,
	}}, []string{"id"}, []string{"tenant_id", "payload", "last_activity"})
	return err
}

func (s *sharedTenantSessionStore) Destroy(ctx context.Context, id string) error {
	if s.tenantID == "" || id == "" {
		return nil
	}
	_, err := db.Table(sharedSessionsTable).
		WhereEq("id", s.storageKey(id)).
		WhereEq("tenant_id", s.tenantID).
		Delete(s.conn.Within(ctx).Context(ctx))
	return err
}

func (s *sharedTenantSessionStore) CollectGarbage(ctx context.Context) error {
	cutoff := clockNow(ctx).Add(-s.lifetime)
	_, err := db.Table(sharedSessionsTable).
		Where("last_activity", "<", cutoff).
		Delete(s.conn.Within(ctx).Context(ctx))
	return err
}
