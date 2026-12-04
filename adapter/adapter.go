// Package adapter holds the database engine adapters that tenant-core uses
// to create, drop, and connect to tenant databases and schemas on PostgreSQL
// (and CockroachDB, YugabyteDB, TimescaleDB), MySQL (and MariaDB, TiDB,
// Vitess), SQLite and DuckDB, libSQL/Turso, SQL Server, ClickHouse, and
// Oracle. Register an Adapter of your own for any other engine.
//
// Only the PostgreSQL, MySQL, and SQLite paths use go.laravel.com's own
// drivers; the others need a db.Driver for their URL scheme.
package adapter

import (
	"context"
	"strings"
	"sync"

	"go.laravel.com/db"
)

// Adapter abstracts engine-specific DDL and connection initialization
// so SeparateDatabase, SeparateSchema, and SharedSchema work across PostgreSQL,
// MySQL, MariaDB, SQLite, CockroachDB, SQL Server, ClickHouse, Oracle, libSQL,
// and any custom database engine registered by an application.
type Adapter interface {
	// IsFileBased reports whether databases live as local files rather than on
	// a network server (for example, SQLite or DuckDB).
	IsFileBased() bool

	// QuoteIdentifier safely quotes a SQL schema, table, database, or role name.
	QuoteIdentifier(identifier string) string

	// CreateDatabase creates the physical database named in cfg.URL if it does
	// not already exist.
	CreateDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error

	// DropDatabase drops the physical database (or deletes local database files)
	// named in cfg.URL if it exists.
	DropDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error

	// CreateUser optionally creates a dedicated database user/role and grants it
	// privileges on the database named in cfg.URL (like Stancl's
	// PermissionControlledMySQLDatabaseManager).
	CreateUser(ctx context.Context, adminCfg db.Config, tenantCfg db.Config, drivers []db.Driver) error

	// DropUser drops the dedicated database user/role from tenantCfg.URL if it exists.
	DropUser(ctx context.Context, adminCfg db.Config, tenantCfg db.Config, drivers []db.Driver) error

	// CreateSchema creates an isolated SQL schema inside baseCfg's database.
	CreateSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error

	// DropSchema drops an isolated SQL schema (and its objects) from baseCfg's database.
	DropSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error

	// ConfigureSchema derives a tenant db.Config bound to schemaName (and any
	// optional fallback schemas) on every connection opened by the pool.
	ConfigureSchema(baseCfg db.Config, schemaName string, fallbacks []string) (db.Config, error)

	// ConfigureSessionTenant derives a tenant db.Config that sets a session-level
	// tenant context variable on every connection (for Row-Level Security).
	ConfigureSessionTenant(baseCfg db.Config, variable string, tenantID string) (db.Config, error)
}

var (
	registryMu sync.RWMutex
	registered = map[string]Adapter{
		// PostgreSQL & PostgreSQL-wire-compatible engines
		"postgres":    postgresAdapter{},
		"postgresql":  postgresAdapter{},
		"cockroach":   postgresAdapter{cockroach: true},
		"cockroachdb": postgresAdapter{cockroach: true},
		"yugabyte":    postgresAdapter{},
		"yugabytedb":  postgresAdapter{},
		"timescaledb": postgresAdapter{},

		// MySQL, MariaDB & MySQL-wire-compatible engines
		"mysql":   mysqlAdapter{},
		"mariadb": mysqlAdapter{mariaDB: true},
		"tidb":    mysqlAdapter{},
		"vitess":  mysqlAdapter{},

		// SQLite, libSQL/Turso & embedded file engines
		"sqlite":  sqliteAdapter{},
		"sqlite3": sqliteAdapter{},
		"duckdb":  sqliteAdapter{defaultExt: ".duckdb"},
		"libsql":  libsqlAdapter{},
		"turso":   libsqlAdapter{},

		// Microsoft SQL Server
		"sqlserver": sqlServerAdapter{},
		"mssql":     sqlServerAdapter{},

		// ClickHouse
		"clickhouse": clickHouseAdapter{},

		// Oracle
		"oracle": oracleAdapter{},
	}
)

// Register registers or overrides an [Adapter] process-wide
// for one or more URL schemes (such as "spanner", "snowflake", or "firebird").
func Register(adapter Adapter, schemes ...string) {
	if adapter == nil {
		panic("tenant-core: adapter.Register called with nil adapter")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, scheme := range schemes {
		normalized := strings.ToLower(strings.TrimSpace(scheme))
		if normalized != "" {
			registered[normalized] = adapter
		}
	}
}

// Lookup returns the adapter registered for scheme.
func Lookup(scheme string) (Adapter, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	a, ok := registered[strings.ToLower(scheme)]
	return a, ok
}
