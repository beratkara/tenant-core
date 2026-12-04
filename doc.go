// Package tenantcore provides enterprise-grade multi-tenant architecture for
// Laravel Go applications with three database isolation modes
// and pluggable multi-database engine adapters:
//
//  1. Separate Database ([SeparateDatabase]): Every tenant owns a dedicated
//     database (PostgreSQL, MySQL, MariaDB, SQLite, CockroachDB, SQL Server,
//     ClickHouse, libSQL/Turso, or custom engines), with optional automatic
//     database and per-tenant SQL user provisioning.
//
//  2. Shared Database, Separate Schema ([SeparateSchema]): Tenants share a
//     single database server/instance while keeping isolated schemas
//     (PostgreSQL search_path schemas, MySQL/MariaDB databases, Oracle
//     schemas, or companion SQLite/DuckDB schema files). SQL Server is not
//     supported in this mode and fails at startup with [ErrUnsupported].
//
//  3. Shared Database, Shared Schema ([SharedSchema]): All tenants share the
//     same database and tables, isolated at the row level by a discriminator
//     column (defaulting to "tenant_id"), with optional engine-level session
//     Row-Level Security (PostgreSQL GUC, SQL Server SESSION_CONTEXT, MySQL
//     session variables, or Oracle CLIENT_IDENTIFIER).
//
// # Key Capabilities
//
//   - Route-group and global HTTP identification: exact domains, subdomains,
//     configurable request headers/query parameters ([RequestDataOptions],
//     defaulting to "X-Tenant" and "tenant" with CORS OPTIONS bypass), URL
//     paths, cookies, and universal central+tenant routes.
//   - Transactions on the tenant's own connection: [Transaction],
//     [TransactionValue], [TransactionWithAttempts], manual [Begin] with
//     [Tx.Commit] and [Tx.Rollback], nested savepoints, [AfterCommit],
//     [CentralTransaction], and [Manager.RunInTransaction].
//   - Tenant-scoped validation rules: [Unique] and [Exists] work like
//     model.Unique and model.Exists but see only the current tenant's rows.
//   - Security: membership verification ([Manager.EnsureMember]), per-tenant
//     session tenant binding ([ScopeSessions]), traversal-safe tenant asset serving
//     ([ServeTenantAsset]).
//   - Extensibility & operations: immutable context [Bootstrapper] pipeline,
//     optional Laravel packages beside the core, atomic provisioning rollback
//     ([WithRollbackOnFailure]), non-throwing support diagnostics
//     ([Manager.Health]), named tenant seeders, and a `tenant-core:*` CLI.
//
// # Optional packages
//
// Optional parts are separate Laravel packages, installed after the Manager:
//
//	Packages: []laravel.Package{tenancy, modules.New(), site.New()},
//
// They are modules (time-bounded module entitlements), impersonation
// (one-time sign-in tokens), maintenance (per-tenant maintenance mode), and
// site (platform subdomains, verified custom domains, canonical redirects).
// tenantconfig and resourcesync are plain helpers. A package left out adds no
// tables, commands, or schedule entries.
package tenantcore
