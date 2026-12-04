package tenantcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
)

// Owned is embedded in Laravel models that live in SharedSchema tables (or in
// portable models designed to run unchanged across SeparateDatabase,
// SeparateSchema, and SharedSchema modes).
//
// Embedding Owned provides:
//   - A mapped `tenant_id` column (`TenantID string`).
//   - Automatic population of `TenantID` from the active tenant context during
//     [model.Create], [model.CreateMany], and [model.CreateRelated].
//   - Automatic cross-tenant write protection during [model.Create],
//     [model.Update], [model.Save], and [model.Delete].
type Owned struct {
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

// Creating implements [model.CreatingHook] to stamp and validate TenantID
// before inserting a new row.
func (o *Owned) Creating(ctx context.Context) error {
	activeID, ok := Current(ctx)
	if !ok {
		if o.TenantID == "" {
			return ErrNoTenant
		}
		return ValidateID(o.TenantID)
	}

	if o.TenantID == "" {
		o.TenantID = activeID
		return nil
	}
	if o.TenantID != activeID {
		return ErrCrossTenant
	}
	return nil
}

// Updating implements [model.UpdatingHook] to prevent modifying rows owned by
// another tenant or reassigning a row's tenant_id.
func (o *Owned) Updating(ctx context.Context, values db.Values) error {
	activeID, ok := Current(ctx)
	if !ok {
		return nil
	}
	if o.TenantID == "" || o.TenantID != activeID {
		return ErrCrossTenant
	}
	if rawNext, exists := values[defaultTenantColumn]; exists {
		nextID, isString := rawNext.(string)
		if !isString || nextID != activeID {
			return ErrCrossTenant
		}
	}
	return nil
}

// Deleting implements [model.DeletingHook] to prevent deleting rows owned by
// another tenant.
func (o *Owned) Deleting(ctx context.Context) error {
	activeID, ok := Current(ctx)
	if !ok {
		return nil
	}
	if o.TenantID == "" || o.TenantID != activeID {
		return ErrCrossTenant
	}
	return nil
}

// Query starts a tenant-safe [model.Builder] for model type T across all three
// isolation modes:
//
//   - If ctx is not inside an active tenant scope, every terminal query on the
//     returned builder fails cleanly with [ErrNoTenant] instead of leaking data.
//   - In [ModeSharedSchema], Query adds `WHERE <tenant_column> = <tenant_id>`.
//   - In [ModeSeparateDatabase] and [ModeSeparateSchema], Query executes on the
//     active tenant's isolated database or schema connection.
//
// Laravel Go has no global query scopes, so a top-level OrWhere added after
// Query would be OR-ed with the tenant condition and widen the result to other
// tenants' rows. Group alternatives with WhereGroup, or apply [Scope] as the
// last call, which parenthesizes every earlier condition:
//
//	model.Query[Post]().WhereEq("a", 1).OrWhereEq("b", 2).Scope(tenantcore.Scope[Post](ctx))
func Query[T any](ctx context.Context) *model.Builder[T] {
	if !IsTenant(ctx) {
		return model.Query[T]().On(db.Unavailable(ErrNoTenant))
	}
	return model.Query[T]().Scope(Scope[T](ctx))
}

// Scope returns a [model.Builder] scope that restricts a query to the active
// tenant. Apply it last (after any OrWhere) so the framework parenthesizes the
// earlier conditions, or pass it to relationship callbacks such as
// model.WithQuery and model.WhereHas so eager loads stay tenant-scoped too:
//
//	posts, err := model.Query[Post]().
//		WithQuery("comments", tenantcore.Scope[Comment](ctx)).
//		Scope(tenantcore.Scope[Post](ctx)).
//		Get(ctx)
//
// Outside a tenant scope the returned function adds an always-false condition,
// so no rows leak.
func Scope[T any](ctx context.Context) func(*model.Builder[T]) *model.Builder[T] {
	scope, ok := activeScope(ctx)
	return func(q *model.Builder[T]) *model.Builder[T] {
		if !ok {
			return q.WhereRaw("1 = 0")
		}
		if scope.mode != ModeSharedSchema {
			return q
		}
		return q.WhereEq(scope.tenantColumn, scope.tenant.ID)
	}
}

// Find fetches a single tenant-owned model of type T by primary key, enforcing
// both active tenant presence and (in SharedSchema mode) tenant row ownership.
func Find[T any](ctx context.Context, key any) (T, error) {
	return Query[T](ctx).Find(ctx, key)
}

// FromRoute resolves the tenant-owned model bound to the route parameter
// param (as model.FromRoute does), returning a not-found error for rows that
// belong to another tenant.
func FromRoute[T any](r model.Request, param string) (T, error) {
	return Query[T](r).FromRoute(r, param)
}

// Create inserts m inside an active tenant scope, failing with [ErrNoTenant] if
// ctx is not inside a tenant context. For models embedding [Owned], TenantID is
// stamped automatically before the insert executes.
func Create[T any](ctx context.Context, m *T) error {
	if !IsTenant(ctx) {
		return ErrNoTenant
	}
	return model.Create(ctx, m)
}

// Update applies values to m after verifying, inside one transaction, that
// the stored row with m's primary key belongs to the active tenant. Unlike
// model.Update, which trusts the in-memory TenantID, Update cannot be tricked
// by a struct whose ID points at another tenant's row.
func Update[T any](ctx context.Context, m *T, values db.Values) error {
	return withOwnedRow(ctx, m, func(tx context.Context) error {
		return model.Update(tx, m, values)
	})
}

// Save writes every column of m after the same ownership check as [Update].
func Save[T any](ctx context.Context, m *T) error {
	return withOwnedRow(ctx, m, func(tx context.Context) error {
		return model.Save(tx, m)
	})
}

// Delete deletes m after the same ownership check as [Update], running the
// model's Deleting hook and Deleted event.
func Delete[T any](ctx context.Context, m *T) error {
	return withOwnedRow(ctx, m, func(tx context.Context) error {
		return model.Delete(tx, m)
	})
}

func withOwnedRow[T any](ctx context.Context, m *T, write func(context.Context) error) error {
	if !IsTenant(ctx) {
		return ErrNoTenant
	}
	return db.Transaction(ctx, func(tx context.Context) error {
		key := model.Keys([]T{*m})[0]
		if _, err := Query[T](tx).LockForUpdate().Find(tx, key); err != nil {
			if db.IsNotFound(err) {
				return ErrCrossTenant
			}
			return err
		}
		return write(tx)
	})
}

// FirstOrCreate is model.FirstOrCreate restricted to the active tenant: in
// SharedSchema mode the tenant column joins attributes, so a matching row of
// another tenant is never returned.
func FirstOrCreate[T any](ctx context.Context, attributes, values db.Values) (T, bool, error) {
	scoped, err := tenantAttributes(ctx, attributes)
	if err != nil {
		var zero T
		return zero, false, err
	}
	return model.FirstOrCreate[T](ctx, scoped, values)
}

// UpdateOrCreate is model.UpdateOrCreate restricted to the active tenant.
func UpdateOrCreate[T any](ctx context.Context, attributes, values db.Values) (T, bool, error) {
	scoped, err := tenantAttributes(ctx, attributes)
	if err != nil {
		var zero T
		return zero, false, err
	}
	return model.UpdateOrCreate[T](ctx, scoped, values)
}

func tenantAttributes(ctx context.Context, attributes db.Values) (db.Values, error) {
	scope, ok := activeScope(ctx)
	if !ok {
		return nil, ErrNoTenant
	}
	if scope.mode != ModeSharedSchema {
		return attributes, nil
	}
	scoped := maps.Clone(attributes)
	if scoped == nil {
		scoped = db.Values{}
	}
	scoped[scope.tenantColumn] = scope.tenant.ID
	return scoped, nil
}

// DeleteByKey deletes the tenant-owned model of type T with primary key key,
// running its Deleting hook and Deleted event. It returns [*db.NotFoundError]
// if the row does not exist or belongs to another tenant.
func DeleteByKey[T any](ctx context.Context, key any) error {
	if !IsTenant(ctx) {
		return ErrNoTenant
	}
	return db.Transaction(ctx, func(tx context.Context) error {
		row, err := Query[T](tx).LockForUpdate().Find(tx, key)
		if err != nil {
			return err
		}
		return model.Delete(tx, &row)
	})
}

// Table starts a tenant-safe [db.Query] for table (such as "orders" or
// "orders as o") across all three isolation modes:
//
//   - Outside a tenant scope, terminal calls fail cleanly with [ErrNoTenant].
//   - In [ModeSharedSchema], Table filters by `<tableOrAlias>.<tenant_column> = <tenant_id>`.
//
// As with [Query], group OrWhere alternatives with WhereGroup. Inserts through
// Table are not stamped with the tenant column; set it explicitly.
func Table(ctx context.Context, table string) *db.Query {
	scope, ok := activeScope(ctx)
	if !ok {
		return db.Table(table).On(db.Unavailable(ErrNoTenant))
	}

	query := db.Table(table)
	if scope.mode == ModeSharedSchema {
		qualifier := extractTableAlias(table)
		return query.Scope(func(q *db.Query) *db.Query {
			return q.WhereEq(qualifier+"."+scope.tenantColumn, scope.tenant.ID)
		})
	}
	return query
}

func extractTableAlias(tableExpr string) string {
	trimmed := strings.TrimSpace(tableExpr)
	lower := strings.ToLower(trimmed)
	if idx := strings.LastIndex(lower, " as "); idx >= 0 {
		return strings.TrimSpace(trimmed[idx+4:])
	}
	if fields := strings.Fields(trimmed); len(fields) >= 2 {
		return fields[len(fields)-1]
	}
	return trimmed
}

// ColumnOption customizes [AddTenantColumn] in table migrations.
type ColumnOption func(*tenantColOptions)

type tenantColOptions struct {
	column  string
	cascade bool
}

// WithColumnName overrides the discriminator column name added by
// [AddTenantColumn] (defaulting to "tenant_id").
func WithColumnName(name string) ColumnOption {
	return func(o *tenantColOptions) {
		o.column = name
	}
}

// WithCascadeDelete adds a foreign key from the tenant column to
// `tenant_core_tenants(id) ON DELETE CASCADE` (for SharedSchema tables sharing
// the central catalogue database).
func WithCascadeDelete() ColumnOption {
	return func(o *tenantColOptions) {
		o.cascade = true
	}
}

// AddTenantColumn adds an indexed `tenant_id` VARCHAR(63) NOT NULL column to a
// schema migration blueprint.
func AddTenantColumn(t *schema.Blueprint, opts ...ColumnOption) *db.Column {
	cfg := tenantColOptions{column: defaultTenantColumn}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	col := t.String(cfg.column).Length(63)
	if cfg.cascade {
		col.References(tenantsTable, "id").CascadeOnDelete()
	}
	col.Index()
	return col
}

// RLSOption customizes [EnablePostgresRLS].
type RLSOption func(*rlsOptions)

type rlsOptions struct {
	column     string
	sessionVar string
	policyName string
}

// WithRLSColumn overrides the column checked by the PostgreSQL RLS policy
// (defaults to "tenant_id").
func WithRLSColumn(column string) RLSOption {
	return func(o *rlsOptions) {
		o.column = column
	}
}

// WithRLSSessionVariable overrides the PostgreSQL GUC read via current_setting
// (defaults to "app.current_tenant").
func WithRLSSessionVariable(variable string) RLSOption {
	return func(o *rlsOptions) {
		o.sessionVar = variable
	}
}

// EnablePostgresRLS enables and forces PostgreSQL Row-Level Security on table,
// creating a policy that restricts SELECT, INSERT, UPDATE, and DELETE to rows
// where `<column> = current_setting('<sessionVar>', true)`.
func EnablePostgresRLS(ctx context.Context, table string, opts ...RLSOption) error {
	conn := db.From(ctx)
	if conn.Dialect() != db.Postgres {
		return errors.New("tenant-core: EnablePostgresRLS is supported only on PostgreSQL")
	}
	if err := ValidateIdentifier(table); err != nil {
		return err
	}

	cfg := rlsOptions{
		column:     defaultTenantColumn,
		sessionVar: defaultRLSSessionParam,
		policyName: table + "_tenant_isolation",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	if err := ValidateIdentifier(cfg.column); err != nil {
		return err
	}
	if err := ValidateIdentifier(cfg.policyName); err != nil {
		return err
	}
	if !postgresGUCPattern.MatchString(cfg.sessionVar) {
		return fmt.Errorf("%w: %q", ErrInvalidIdentifier, cfg.sessionVar)
	}

	quotedTable := `"` + table + `"`
	quotedCol := `"` + cfg.column + `"`
	quotedPolicy := `"` + cfg.policyName + `"`
	expr := fmt.Sprintf("%s = current_setting('%s', true)", quotedCol, cfg.sessionVar)

	statements := []string{
		"ALTER TABLE " + quotedTable + " ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE " + quotedTable + " FORCE ROW LEVEL SECURITY",
		"DROP POLICY IF EXISTS " + quotedPolicy + " ON " + quotedTable,
		"CREATE POLICY " + quotedPolicy + " ON " + quotedTable + " USING (" + expr + ") WITH CHECK (" + expr + ")",
	}
	for _, stmt := range statements {
		if _, err := db.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// ExistsInTenant reports whether at least one row in table has column == value
// within the active tenant scope (mirroring Stancl's HasScopedValidationRules::exists).
func ExistsInTenant(ctx context.Context, table string, column string, value any) (bool, error) {
	if err := ValidateIdentifier(table); err != nil {
		return false, err
	}
	if err := ValidateIdentifier(column); err != nil {
		return false, err
	}
	return Table(ctx, table).WhereEq(column, value).Exists(ctx)
}

// UniqueInTenant reports whether no row in table already uses column == value
// within the active tenant scope, optionally excluding ignoreID on the "id"
// primary key column during updates (mirroring HasScopedValidationRules::unique).
func UniqueInTenant(ctx context.Context, table string, column string, value any, ignoreID ...any) (bool, error) {
	if err := ValidateIdentifier(table); err != nil {
		return false, err
	}
	if err := ValidateIdentifier(column); err != nil {
		return false, err
	}
	q := Table(ctx, table).WhereEq(column, value)
	if len(ignoreID) > 0 && ignoreID[0] != nil {
		q = q.Where("id", "!=", ignoreID[0])
	}
	exists, err := q.Exists(ctx)
	if err != nil {
		return false, err
	}
	return !exists, nil
}

// CacheKey prefixes key with the active tenant's namespace ("tenant:<id>:<key>")
// so shared Redis, memory, or database caches never collide across tenants.
func CacheKey(ctx context.Context, key string) (string, error) {
	id, ok := Current(ctx)
	if !ok {
		return "", ErrNoTenant
	}
	return "tenant:" + id + ":" + cmp.Or(strings.TrimSpace(key), "default"), nil
}

// MustCacheKey returns CacheKey(ctx, key) and panics with ErrNoTenant if ctx
// has no active tenant.
func MustCacheKey(ctx context.Context, key string) string {
	scoped, err := CacheKey(ctx, key)
	if err != nil {
		panic(err)
	}
	return scoped
}

// StoragePath builds a traversal-safe relative storage path under
// "tenants/<tenantID>/..." for use with go.laravel.com/storage.
func StoragePath(ctx context.Context, elements ...string) (string, error) {
	id, ok := Current(ctx)
	if !ok {
		return "", ErrNoTenant
	}

	joined := path.Clean("/" + strings.Join(elements, "/"))
	rel := strings.TrimPrefix(joined, "/")
	if rel == "" || rel == "." {
		return "tenants/" + id, nil
	}
	if strings.HasPrefix(rel, "..") {
		return "", errors.New("tenant-core: invalid relative storage path")
	}
	return "tenants/" + id + "/" + rel, nil
}
