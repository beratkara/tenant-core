package tenantcore

import (
	"context"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/session"
	"go.laravel.com/web"
)

// isolator defines the internal contract implemented by each of the
// three database isolation architectures (SeparateDatabase, SeparateSchema,
// and SharedSchema).
type isolator interface {
	mode() IsolationMode
	tenantColumn() string
	validateWithApp(appCfg *config.Config, drivers []db.Driver) error
	registerMigrations(r *laravel.Registrar, migrations []db.Migration)
	provision(central context.Context, tenant Tenant) error
	deprovision(central context.Context, tenant Tenant) error
	enter(ctx context.Context, tenant Tenant, work func(context.Context) error) error
	acquire(ctx context.Context, tenant Tenant) (context.Context, func(), error)
	migrate(central context.Context, tenant Tenant) (int, error)
	migrateFresh(central context.Context, tenant Tenant) (int, error)
	migrationStatus(central context.Context, tenant Tenant) ([]db.MigrationStatus, error)
	sessionStore(r *web.Request) session.Store
	pruneSessions(central context.Context, tenants []Tenant) error
	evictPool(tenantID string) error
	poolStats() PoolStats
	close() error
}

// enterWith runs work inside tenant's scope, releasing the lease when work
// returns.
func enterWith(s isolator, ctx context.Context, tenant Tenant, work func(context.Context) error) error {
	tenantCtx, release, err := s.acquire(ctx, tenant)
	if err != nil {
		return err
	}
	defer release()
	return work(tenantCtx)
}
