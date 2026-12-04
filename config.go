package tenantcore

import (
	"context"
	"path/filepath"
	"time"

	"go.laravel.com/db"
)

const (
	defaultMaxPools          = 32
	defaultTenantColumn      = "tenant_id"
	defaultRLSSessionParam   = "app.current_tenant"
	defaultVerifyPrefix      = "_tenantcore"
	defaultVerifyTokenPrefix = "tenant-verify="
)

// Isolation configures how tenant data is isolated at the database layer.
// Choose an Isolation: [SeparateDatabase], [SeparateSchema], or [SharedSchema].
type Isolation interface {
	Mode() IsolationMode
	build(manager *Manager) (isolator, error)
}

// Seeder fills a tenant's tables with rows, like a laravel.Seeder but run
// inside a tenant's context. Start each Name with your application or package
// name (such as "billing:plans") so names stay unique.
type Seeder struct {
	// Name identifies the seeder for Manager.Seed and `tenant-core:seed --seeder`.
	Name string
	// Run writes the rows. ctx is bound to the tenant's database transaction.
	Run func(ctx context.Context, tenant Tenant) error
}

// Config describes how a single Laravel application identifies, provisions,
// and isolates its tenants.
type Config struct {
	// Isolation selects one of the three database isolation models:
	//   - SeparateDatabase(...)
	//   - SeparateSchema(...)
	//   - SharedSchema(...)
	//
	// If Isolation is nil and Database is provided, SeparateDatabase is used
	// automatically for convenience and backward compatibility.
	Isolation Isolation

	// CentralHosts lists hostnames (and IP literals such as "127.0.0.1" or
	// "localhost") that serve the central application without entering a
	// tenant context during global domain identification.
	CentralHosts []string

	// Drivers lists the database drivers (such as postgres.Driver,
	// mysql.Driver, sqlite.Driver, or custom drivers) used to open tenant
	// database connections.
	Drivers []db.Driver

	// Adapters optionally overrides or registers custom DatabaseAdapter
	// implementations per URL scheme for this Manager instance.
	Adapters map[string]DatabaseAdapter

	// Migrations lists the schema migrations belonging to tenant tables.
	//   - In SeparateDatabase and SeparateSchema modes, these run once per tenant.
	//   - In SharedSchema mode, these register once on the shared database.
	Migrations []db.Migration

	// Seeders lists the tenant seeders, in the order Manager.Seed runs them
	// when no names are given. `laravel tenant-core:seed` runs them too.
	Seeders []Seeder

	// Bootstrappers lists custom TenancyBootstrappers executed whenever a
	// request, job, or Manager.Run enters a tenant scope, with cleanup run in
	// reverse order on exit.
	Bootstrappers []Bootstrapper

	// Resolve optionally customizes how incoming non-central HTTP requests
	// map to a tenant ID during global middleware execution. Set DisableGlobalIdentify
	// if you prefer attaching route-level identification middleware exclusively.
	Resolve Resolver

	// CentralResolve optionally enters a tenant on CentralHosts during global
	// middleware, before the web group's session, CSRF, and auth middleware
	// run. Return ErrNotFound to stay central. Use it (for example with
	// RequestDataResolver) when web routes on a central host select the
	// tenant with an X-Tenant header; route-group identification runs too
	// late for sessions and is meant for API and bare routes.
	CentralResolve Resolver

	// DisableGlobalIdentify disables automatic global host identification so
	// tenancy is initialized solely on route groups using Manager.IdentifyBy*
	// middlewares.
	DisableGlobalIdentify bool

	// CacheTTL enables an in-memory TTL cache for central tenant and domain
	// lookups. Zero disables caching so every lookup reads directly from
	// the central database writer.
	CacheTTL time.Duration

	// CacheStore names a Laravel cache store (such as "redis" or "database")
	// that holds the catalogue cache so every server sees a suspension,
	// deletion, or domain change at once. Empty keeps the cache in this
	// process only, where other servers notice changes only after CacheTTL.
	CacheStore string

	// OnProvision is an optional callback invoked inside the newly entered
	// tenant context during Create, right before the tenant is marked active.
	// It runs in one tenant transaction: returning an error rolls back every
	// row it wrote.
	OnProvision func(ctx context.Context, tenant Tenant) error

	// BeforeDelete is an optional callback invoked on the central context
	// right before Manager.Delete deprovisions and removes a tenant (for
	// example, to release hardware trackers back into a central pool).
	BeforeDelete func(ctx context.Context, tenant Tenant) error

	// --- Convenience shortcuts for SeparateDatabase when Isolation is nil ---

	// Database returns connection settings for a tenant ID when using the
	// default SeparateDatabase mode without wrapping in SeparateDatabase(...).
	Database func(ctx context.Context, tenantID string) (db.Config, error)

	// CreateDatabase enables CREATE DATABASE during provisioning when using
	// the shortcut Database field.
	CreateDatabase bool

	// MaxPools bounds open tenant connection pools per process when using
	// the shortcut Database field. Zero selects 32.
	MaxPools int
}

// SeparateDatabase configures the Separate Database per tenant isolation.
type SeparateDatabase struct {
	// Database returns stable connection settings for the given tenant ID.
	// Credentials may be fetched dynamically from a secret manager.
	Database func(ctx context.Context, tenantID string) (db.Config, error)

	// AdminDatabase optionally provides elevated server credentials used only
	// during CREATE/DROP DATABASE and CREATE/DROP USER operations (for example,
	// when tenant URLs use restricted per-tenant database users). When nil,
	// credentials from Database (or central DATABASE_URL) are used.
	AdminDatabase func(ctx context.Context) (db.Config, error)

	// CreateDatabase creates the physical database automatically during
	// provisioning via the scheme's DatabaseAdapter.
	CreateDatabase bool

	// CreateDatabaseUser creates a dedicated SQL user/role for each tenant
	// database and grants privileges on it (like Stancl's
	// PermissionControlledMySQLDatabaseManager). Requires AdminDatabase or
	// central admin credentials.
	CreateDatabaseUser bool

	// DropOnDelete drops the tenant database (and dedicated database user when
	// CreateDatabaseUser is true) when Manager.Delete is called.
	DropOnDelete bool

	// MaxPools bounds the number of simultaneously open tenant connection
	// pools in this process. Zero defaults to 32.
	MaxPools int
}

// SQLiteFilePerTenant returns a Database callback that stores each tenant's
// SQLite database at <directory>/<tenantID>.sqlite.
func SQLiteFilePerTenant(directory string) func(context.Context, string) (db.Config, error) {
	return func(_ context.Context, tenantID string) (db.Config, error) {
		return db.Config{
			URL: "sqlite:" + filepath.Join(directory, tenantID+".sqlite"),
		}, nil
	}
}

// SeparateSchema configures the Shared Database, Separate Schema isolation.
type SeparateSchema struct {
	// Database optionally returns the base shared database connection settings.
	// When nil, the application's central database configuration is reused.
	Database func(ctx context.Context) (db.Config, error)

	// SchemaName maps a tenant ID to its SQL schema name.
	// When nil, it defaults to "tenant_" + strings.ReplaceAll(id, "-", "_").
	SchemaName func(tenantID string) string

	// DropOnDelete drops the tenant's schema when Manager.Delete is called.
	DropOnDelete bool

	// SearchPathFallback optionally appends fallback schemas (such as
	// "public" for shared PostgreSQL/TimescaleDB/PostGIS extensions) after
	// the tenant's schema.
	SearchPathFallback []string

	// MaxPools bounds the number of open schema-scoped connection pools in
	// this process. Zero defaults to 32.
	MaxPools int
}

// SharedSchema configures the Shared Database, Shared Schema
// (row-level tenancy) isolation.
type SharedSchema struct {
	// Column names the tenant discriminator column on shared tables.
	// Empty defaults to "tenant_id".
	Column string

	// Database optionally points all tenants at a dedicated shared database
	// separate from the central catalogue database. When nil, tenants share
	// the central application database with zero extra connection pools.
	Database func(ctx context.Context) (db.Config, error)

	// PurgeTables optionally lists shared tenant table names whose rows
	// matching Column = tenantID should be deleted automatically inside a
	// transaction when Manager.Delete is called.
	PurgeTables []string

	// PostgresRLS (or SessionRLS) configures per-tenant connection pools that
	// bind a session-level tenant parameter on every connection via the
	// scheme's DatabaseAdapter (PostgreSQL GUC, SQL Server SESSION_CONTEXT,
	// MySQL @var, Oracle CLIENT_IDENTIFIER, etc.).
	PostgresRLS bool

	// SessionRLS is a database-agnostic alias for PostgresRLS.
	SessionRLS bool

	// SessionVariable overrides the session setting name used when PostgresRLS
	// or SessionRLS is enabled. Empty defaults to "app.current_tenant".
	SessionVariable string

	// MaxPools bounds open tenant pools when session-level RLS is enabled.
	// Zero defaults to 32.
	MaxPools int
}
