package tenantcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/beratkara/tenant-core/adapter"
	"github.com/beratkara/tenant-core/internal/pool"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/session"
	"go.laravel.com/web"
)

func (SeparateDatabase) Mode() IsolationMode {
	return ModeSeparateDatabase
}

func (spec SeparateDatabase) build(manager *Manager) (isolator, error) {
	maxPools := cmp.Or(spec.MaxPools, defaultMaxPools)
	if maxPools < 1 {
		return nil, errors.New("tenant-core: SeparateDatabase requires MaxPools >= 1")
	}
	if spec.Database == nil {
		return nil, errors.New("tenant-core: SeparateDatabase requires a Database callback")
	}

	return &databaseIsolator{
		manager: manager,
		cfg:     spec,
		pools:   pool.New(maxPools, ErrPoolBusy, ErrClosed),
	}, nil
}

// databaseIsolator isolates each tenant in its own physical database, delegating
// engine-specific DDL and user management to the scheme's DatabaseAdapter.
type databaseIsolator struct {
	manager *Manager
	cfg     SeparateDatabase
	pools   *pool.Cache
}

func (*databaseIsolator) mode() IsolationMode {
	return ModeSeparateDatabase
}

func (*databaseIsolator) tenantColumn() string {
	return defaultTenantColumn
}

func (s *databaseIsolator) validateWithApp(_ *config.Config, drivers []db.Driver) error {
	if len(drivers) == 0 {
		return errors.New("tenant-core: configure Config.Drivers with at least one database driver")
	}
	return nil
}

func (*databaseIsolator) registerMigrations(_ *laravel.Registrar, _ []db.Migration) {}

func (s *databaseIsolator) resolveAdminConfig(central context.Context, fallback db.Config) (db.Config, error) {
	if s.cfg.AdminDatabase != nil {
		return s.cfg.AdminDatabase(central)
	}
	if centralCfg, err := s.manager.defaultDBConfig(); err == nil {
		return centralCfg, nil
	}
	return fallback, nil
}

func (s *databaseIsolator) provision(central context.Context, tenant Tenant) error {
	if s.cfg.CreateDatabase || s.cfg.CreateDatabaseUser {
		tenantCfg, err := s.cfg.Database(central, tenant.ID)
		if err != nil {
			return err
		}
		engine, _, err := s.manager.adapterForURL(tenantCfg.URL)
		if err != nil {
			return err
		}

		adminCfg, err := s.resolveAdminConfig(central, tenantCfg)
		if err != nil {
			return err
		}

		if s.cfg.CreateDatabase && !engine.IsFileBased() {
			ddlCfg := tenantCfg
			if s.cfg.AdminDatabase != nil {
				if _, _, dbName, pErr := adapter.Credentials(tenantCfg.URL); pErr == nil && dbName != "" {
					if rewritten, rwErr := adapter.ReplaceDatabase(adminCfg.URL, dbName); rwErr == nil {
						ddlCfg = adminCfg
						ddlCfg.URL = rewritten
					}
				}
			}
			if err := engine.CreateDatabase(central, ddlCfg, s.manager.config.Drivers); err != nil {
				return fmt.Errorf("create database for %q: %w", tenant.ID, err)
			}
		}

		if s.cfg.CreateDatabaseUser && !engine.IsFileBased() {
			if err := engine.CreateUser(central, adminCfg, tenantCfg, s.manager.config.Drivers); err != nil {
				return fmt.Errorf("create database user for %q: %w", tenant.ID, err)
			}
		}
	}

	return s.enter(central, tenant, func(tenantCtx context.Context) error {
		_, err := s.migrator(tenantCtx).Migrate(tenantCtx)
		return err
	})
}

func (s *databaseIsolator) deprovision(central context.Context, tenant Tenant) error {
	if err := s.pools.Evict(tenant.ID); err != nil {
		return err
	}
	if !s.cfg.DropOnDelete {
		return nil
	}

	tenantCfg, err := s.cfg.Database(central, tenant.ID)
	if err != nil {
		return err
	}
	engine, _, err := s.manager.adapterForURL(tenantCfg.URL)
	if err != nil {
		return err
	}

	if engine.IsFileBased() {
		return engine.DropDatabase(central, tenantCfg, s.manager.config.Drivers)
	}

	adminCfg, err := s.resolveAdminConfig(central, tenantCfg)
	if err != nil {
		return err
	}

	ddlCfg := tenantCfg
	if s.cfg.AdminDatabase != nil {
		if _, _, dbName, pErr := adapter.Credentials(tenantCfg.URL); pErr == nil && dbName != "" {
			if rewritten, rwErr := adapter.ReplaceDatabase(adminCfg.URL, dbName); rwErr == nil {
				ddlCfg = adminCfg
				ddlCfg.URL = rewritten
			}
		}
	}

	dropErr := engine.DropDatabase(central, ddlCfg, s.manager.config.Drivers)
	var userErr error
	if s.cfg.CreateDatabaseUser {
		userErr = engine.DropUser(central, adminCfg, tenantCfg, s.manager.config.Drivers)
	}
	return errors.Join(dropErr, userErr)
}

func (s *databaseIsolator) enter(ctx context.Context, tenant Tenant, work func(context.Context) error) error {
	return enterWith(s, ctx, tenant, work)
}

// acquire leases the tenant connection and runs the bootstrappers; release
// undoes both.
func (s *databaseIsolator) acquire(ctx context.Context, tenant Tenant) (context.Context, func(), error) {
	central := Central(ctx)
	pool, release, err := s.pools.Acquire(ctx, tenant.ID, func() (*db.DB, error) {
		dbCfg, cfgErr := s.cfg.Database(central, tenant.ID)
		if cfgErr != nil {
			return nil, cfgErr
		}
		return s.manager.openConfiguredPool(central, dbCfg)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("tenant %q: %w", tenant.ID, err)
	}

	scopedCtx := withTenantScope(ctx, pool, tenant, db.From(central), ModeSeparateDatabase, defaultTenantColumn)
	return s.manager.bootstrapScope(scopedCtx, tenant, release)
}

func (s *databaseIsolator) migrate(central context.Context, tenant Tenant) (int, error) {
	var applied int
	err := s.enter(central, tenant, func(tenantCtx context.Context) error {
		var migErr error
		applied, migErr = s.migrator(tenantCtx).Migrate(tenantCtx)
		return migErr
	})
	return applied, err
}

func (s *databaseIsolator) migrateFresh(central context.Context, tenant Tenant) (int, error) {
	var applied int
	err := s.enter(central, tenant, func(tenantCtx context.Context) error {
		var migErr error
		applied, migErr = s.migrator(tenantCtx).Fresh(tenantCtx)
		return migErr
	})
	return applied, err
}

func (s *databaseIsolator) migrationStatus(central context.Context, tenant Tenant) ([]db.MigrationStatus, error) {
	var statuses []db.MigrationStatus
	err := s.enter(central, tenant, func(tenantCtx context.Context) error {
		var statusErr error
		statuses, statusErr = s.migrator(tenantCtx).Status(tenantCtx)
		return statusErr
	})
	return statuses, err
}

func (s *databaseIsolator) sessionStore(r *web.Request) session.Store {
	sessCfg := s.manager.sessionLifetime(r)
	return session.NewDatabaseStore(db.From(r), sessCfg.Table, sessCfg.Lifetime)
}

func (s *databaseIsolator) pruneSessions(central context.Context, tenants []Tenant) error {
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

func (s *databaseIsolator) migrator(tenantCtx context.Context) db.Migrator {
	migrations := append(
		[]db.Migration{{Name: "0000_tenant_core_sessions", Run: session.CreateTable}},
		s.manager.config.Migrations...,
	)
	return db.Migrator{
		DB:         db.From(tenantCtx),
		Migrations: migrations,
	}
}

func (s *databaseIsolator) evictPool(tenantID string) error {
	return s.pools.Evict(tenantID)
}

func (s *databaseIsolator) poolStats() PoolStats {
	return s.pools.Stats()
}

func (s *databaseIsolator) close() error {
	return s.pools.Close()
}
