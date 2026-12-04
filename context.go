package tenantcore

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/log"
)

type scopeKey struct{}
type domainScopeKey struct{}

// tenantScope holds the state attached to a context while executing inside a tenant.
type tenantScope struct {
	tenant       Tenant
	conn         *db.DB
	central      *db.DB
	mode         IsolationMode
	tenantColumn string
}

func withTenantScope(
	ctx context.Context,
	tenantConn *db.DB,
	tenant Tenant,
	centralConn *db.DB,
	mode IsolationMode,
	column string,
) context.Context {
	if tenantConn != nil {
		ctx = tenantConn.Context(ctx)
	}
	if column == "" {
		column = defaultTenantColumn
	}
	scope := tenantScope{
		tenant:       tenant.Clone(),
		conn:         tenantConn,
		central:      centralConn,
		mode:         mode,
		tenantColumn: column,
	}
	ctx = log.With(ctx, "tenant_id", tenant.ID)
	return context.WithValue(ctx, scopeKey{}, scope)
}

func withResolvedDomain(ctx context.Context, domain Domain) context.Context {
	return context.WithValue(ctx, domainScopeKey{}, domain)
}

func activeScope(ctx context.Context) (tenantScope, bool) {
	if ctx == nil {
		return tenantScope{}, false
	}
	scope, ok := ctx.Value(scopeKey{}).(tenantScope)
	return scope, ok && scope.tenant.ID != ""
}

// Current returns the active tenant ID in ctx, if any.
func Current(ctx context.Context) (string, bool) {
	scope, ok := activeScope(ctx)
	if !ok {
		return "", false
	}
	return scope.tenant.ID, true
}

// CurrentTenant returns a copy of the full active Tenant record in ctx,
// including its Name, Email, Phone, OwnerID, Status, and Data metadata.
func CurrentTenant(ctx context.Context) (Tenant, bool) {
	scope, ok := activeScope(ctx)
	if !ok {
		return Tenant{}, false
	}
	return scope.tenant.Clone(), true
}

// CurrentDomain returns the Domain record through which the current HTTP
// request was resolved (equivalent to DomainTenantResolver::$currentDomain).
// Returns (Domain{}, false) when tenancy was entered via header, CLI, or queue.
func CurrentDomain(ctx context.Context) (Domain, bool) {
	if ctx == nil {
		return Domain{}, false
	}
	d, ok := ctx.Value(domainScopeKey{}).(Domain)
	return d, ok && d.Host != ""
}

// MustCurrent returns the active tenant ID in ctx and panics with ErrNoTenant
// if ctx is not inside a tenant scope.
func MustCurrent(ctx context.Context) string {
	id, ok := Current(ctx)
	if !ok {
		panic(ErrNoTenant)
	}
	return id
}

// IsTenant reports whether ctx currently executes inside a tenant scope.
func IsTenant(ctx context.Context) bool {
	_, ok := activeScope(ctx)
	return ok
}

// IsCentral reports whether ctx executes in the central scope (no active tenant).
func IsCentral(ctx context.Context) bool {
	return !IsTenant(ctx)
}

// CurrentMode returns the IsolationMode of the active tenant scope in ctx.
func CurrentMode(ctx context.Context) (IsolationMode, bool) {
	scope, ok := activeScope(ctx)
	if !ok {
		return "", false
	}
	return scope.mode, true
}

// TenantColumn returns the tenant discriminator column name for ctx (defaulting
// to "tenant_id").
func TenantColumn(ctx context.Context) string {
	if scope, ok := activeScope(ctx); ok && scope.tenantColumn != "" {
		return scope.tenantColumn
	}
	return defaultTenantColumn
}

// Central derives a context bound to the central database with any active
// tenant and domain scope cleared, without mutating the caller's context.
func Central(ctx context.Context) context.Context {
	scope, ok := activeScope(ctx)
	if !ok {
		return ctx
	}
	centralCtx := ctx
	if scope.central != nil {
		// Within keeps a transaction the caller opened on the central pool
		// (for example in SharedSchema mode, where tenant and central share a
		// connection) instead of silently escaping it.
		centralCtx = scope.central.Within(ctx).Context(ctx)
	}
	centralCtx = log.Without(centralCtx, "tenant_id")
	centralCtx = context.WithValue(centralCtx, domainScopeKey{}, Domain{})
	return context.WithValue(centralCtx, scopeKey{}, tenantScope{})
}
