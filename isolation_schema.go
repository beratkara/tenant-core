package tenantcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/beratkara/tenant-core/internal/pool"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/session"
	"go.laravel.com/web"
)

func (SeparateSchema) Mode() IsolationMode {
	return ModeSeparateSchema
}

func (spec SeparateSchema) build(manager *Manager) (isolator, error) {
	maxPools := cmp.Or(spec.MaxPools, defaultMaxPools)
	if maxPools < 1 {
		return nil, errors.New("tenant-core: SeparateSchema requires MaxPools >= 1")
	}

	for _, fallback := range spec.SearchPathFallback {
		if err := ValidateIdentifier(fallback); err != nil {
			return nil, fmt.Errorf("tenant-core: invalid SearchPathFallback %q: %w", fallback, err)
		}
	}

	cfg := spec
	cfg.SearchPathFallback = slices.Clone(cfg.SearchPathFallback)

	return &schemaIsolator{
		manager: manager,
		cfg:     cfg,
		pools:   pool.New(maxPools, ErrPoolBusy, ErrClosed),
	}, nil
}

// schemaIsolator shares a single database server/instance across tenants while
// giving each tenant an isolated schema via the scheme's DatabaseAdapter.
type schemaIsolator struct {
	manager *Manager
	cfg     SeparateSchema
	pools   *pool.Cache
}

func (*schemaIsolator) mode() IsolationMode {
	return ModeSeparateSchema
}

func (*schemaIsolator) tenantColumn() string {
	return defaultTenantColumn
}

func (s *schemaIsolator) validateWithApp(appCfg *config.Config, drivers []db.Driver) error {
	if len(drivers) == 0 {
		return errors.New("tenant-core: configure Config.Drivers with at least one database driver")
	}
	if s.cfg.Database == nil && (appCfg == nil || (appCfg.Database.URL == "" && appCfg.Database.Default == "")) {
		return errors.New("tenant-core: SeparateSchema requires either SeparateSchema.Database or a configured application DATABASE_URL")
	}
	// Catch engines that cannot isolate schemas (such as SQL Server) at
	// startup instead of on the first tenant request.
	if s.cfg.Database == nil {
		if baseCfg, err := s.manager.defaultDBConfig(); err == nil {
			if _, _, err := s.buildTenantDBConfig(baseCfg, "tenant_core_check"); errors.Is(err, ErrUnsupported) {
				return err
			}
		}
	}
	return nil
}

func (*schemaIsolator) registerMigrations(_ *laravel.Registrar, _ []db.Migration) {}

func (s *schemaIsolator) schemaNameFor(tenantID string) (string, error) {
	var raw string
	if s.cfg.SchemaName != nil {
		raw = s.cfg.SchemaName(tenantID)
	} else {
		raw = "tenant_" + strings.ReplaceAll(tenantID, "-", "_")
	}
	if err := ValidateIdentifier(raw); err != nil {
		return "", fmt.Errorf("schema for tenant %q: %w", tenantID, err)
	}
	return raw, nil
}

func (s *schemaIsolator) resolveBaseConfig(central context.Context) (db.Config, error) {
	if s.cfg.Database != nil {
		return s.cfg.Database(central)
	}
	return s.manager.defaultDBConfig()
}

func (s *schemaIsolator) buildTenantDBConfig(baseCfg db.Config, schemaName string) (db.Config, string, error) {
	engine, scheme, err := s.manager.adapterForURL(baseCfg.URL)
	if err != nil {
		return db.Config{}, "", err
	}
	tenantCfg, err := engine.ConfigureSchema(baseCfg, schemaName, s.cfg.SearchPathFallback)
	if err != nil {
		return db.Config{}, "", err
	}
	return tenantCfg, scheme, nil
}

func (s *schemaIsolator) provision(central context.Context, tenant Tenant) error {
	schemaName, err := s.schemaNameFor(tenant.ID)
	if err != nil {
		return err
	}
	baseCfg, err := s.resolveBaseConfig(central)
	if err != nil {
		return err
	}
	engine, _, err := s.manager.adapterForURL(baseCfg.URL)
	if err != nil {
		return err
	}

	if err := engine.CreateSchema(central, baseCfg, schemaName, s.manager.config.Drivers); err != nil {
		return fmt.Errorf("create schema %q: %w", schemaName, err)
	}

	return s.enter(central, tenant, func(tenantCtx context.Context) error {
		_, migErr := s.migrator(tenantCtx).Migrate(tenantCtx)
		return migErr
	})
}

func (s *schemaIsolator) deprovision(central context.Context, tenant Tenant) error {
	if err := s.pools.Evict(tenant.ID); err != nil {
		return err
	}
	if !s.cfg.DropOnDelete {
		return nil
	}

	schemaName, err := s.schemaNameFor(tenant.ID)
	if err != nil {
		return err
	}
	baseCfg, err := s.resolveBaseConfig(central)
	if err != nil {
		return err
	}
	engine, _, err := s.manager.adapterForURL(baseCfg.URL)
	if err != nil {
		return err
	}

	return engine.DropSchema(central, baseCfg, schemaName, s.manager.config.Drivers)
}

func (s *schemaIsolator) enter(ctx context.Context, tenant Tenant, work func(context.Context) error) error {
	return enterWith(s, ctx, tenant, work)
}

// acquire leases the tenant connection and runs the bootstrappers; release
// undoes both.
func (s *schemaIsolator) acquire(ctx context.Context, tenant Tenant) (context.Context, func(), error) {
	central := Central(ctx)
	schemaName, err := s.schemaNameFor(tenant.ID)
	if err != nil {
		return nil, nil, err
	}

	pool, release, err := s.pools.Acquire(ctx, tenant.ID, func() (*db.DB, error) {
		baseCfg, cfgErr := s.resolveBaseConfig(central)
		if cfgErr != nil {
			return nil, cfgErr
		}
		tenantCfg, _, buildErr := s.buildTenantDBConfig(baseCfg, schemaName)
		if buildErr != nil {
			return nil, buildErr
		}
		return s.manager.openConfiguredPool(central, tenantCfg)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("tenant %q: %w", tenant.ID, err)
	}

	scopedCtx := withTenantScope(ctx, pool, tenant, db.From(central), ModeSeparateSchema, defaultTenantColumn)
	return s.manager.bootstrapScope(scopedCtx, tenant, release)
}

func (s *schemaIsolator) migrate(central context.Context, tenant Tenant) (int, error) {
	var applied int
	err := s.enter(central, tenant, func(tenantCtx context.Context) error {
		var migErr error
		applied, migErr = s.migrator(tenantCtx).Migrate(tenantCtx)
		return migErr
	})
	return applied, err
}

// migrateFresh drops and recreates the tenant's schema, then runs every
// tenant migration. Unlike db.Migrator.Fresh, which on PostgreSQL also drops
// routines, types, and sequences in every schema on the search_path, this
// never touches SearchPathFallback schemas such as "public" that all tenants
// share.
func (s *schemaIsolator) migrateFresh(central context.Context, tenant Tenant) (int, error) {
	schemaName, err := s.schemaNameFor(tenant.ID)
	if err != nil {
		return 0, err
	}
	baseCfg, err := s.resolveBaseConfig(central)
	if err != nil {
		return 0, err
	}
	engine, _, err := s.manager.adapterForURL(baseCfg.URL)
	if err != nil {
		return 0, err
	}

	if err := s.pools.Evict(tenant.ID); err != nil {
		return 0, err
	}
	if err := engine.DropSchema(central, baseCfg, schemaName, s.manager.config.Drivers); err != nil {
		return 0, fmt.Errorf("drop schema %q: %w", schemaName, err)
	}
	if err := engine.CreateSchema(central, baseCfg, schemaName, s.manager.config.Drivers); err != nil {
		return 0, fmt.Errorf("create schema %q: %w", schemaName, err)
	}
	return s.migrate(central, tenant)
}

func (s *schemaIsolator) migrationStatus(central context.Context, tenant Tenant) ([]db.MigrationStatus, error) {
	var statuses []db.MigrationStatus
	err := s.enter(central, tenant, func(tenantCtx context.Context) error {
		var statusErr error
		statuses, statusErr = s.migrator(tenantCtx).Status(tenantCtx)
		return statusErr
	})
	return statuses, err
}

func (s *schemaIsolator) sessionStore(r *web.Request) session.Store {
	sessCfg := s.manager.sessionLifetime(r)
	return session.NewDatabaseStore(db.From(r), sessCfg.Table, sessCfg.Lifetime)
}

func (s *schemaIsolator) pruneSessions(central context.Context, tenants []Tenant) error {
	sessCfg := s.manager.sessionLifetime(central)
	for _, tenant := range tenants {
		err := s.enter(central, tenant, func(tenantCtx context.Context) error {
			store := session.NewDatabaseStore(db.From(tenantCtx), sessCfg.Table, sessCfg.Lifetime)
			return store.CollectGarbage(tenantCtx)
		})
		if err != nil {
			return fmt.Errorf("prune sessions for %q: %w", tenant.ID, err)
		}
	}
	return nil
}

func (s *schemaIsolator) migrator(tenantCtx context.Context) db.Migrator {
	migrations := append(
		[]db.Migration{{Name: "0000_tenant_core_sessions", Run: session.CreateTable}},
		s.manager.config.Migrations...,
	)
	return db.Migrator{
		DB:         db.From(tenantCtx),
		Migrations: migrations,
	}
}

func (s *schemaIsolator) evictPool(tenantID string) error {
	return s.pools.Evict(tenantID)
}

func (s *schemaIsolator) poolStats() PoolStats {
	return s.pools.Stats()
}

func (s *schemaIsolator) close() error {
	return s.pools.Close()
}
