package tenantcore

import (
	"context"
	"sync"
)

// Bootstrapper extends tenant context initialization and teardown with
// application-specific concerns (such as permission cache keys, OpenTelemetry
// span attributes, tenant configuration overrides, or custom Redis/storage
// clients), mirroring Stancl Tenancy's TenancyBootstrapper contract in an
// immutable, goroutine-safe Go context style.
type Bootstrapper interface {
	// Bootstrap derives an enriched context for tenant and optionally returns a
	// cleanup callback executed when the tenant scope exits.
	Bootstrap(ctx context.Context, tenant Tenant) (derived context.Context, cleanup func(), err error)
}

// BootstrapperFunc adapts a plain function to the [Bootstrapper] interface.
type BootstrapperFunc func(ctx context.Context, tenant Tenant) (context.Context, func(), error)

// Bootstrap invokes f(ctx, tenant).
func (f BootstrapperFunc) Bootstrap(ctx context.Context, tenant Tenant) (context.Context, func(), error) {
	return f(ctx, tenant)
}

// bootstrapScope runs the bootstrappers on a freshly scoped context and
// combines their cleanup with releasing the connection lease.
func (m *Manager) bootstrapScope(ctx context.Context, tenant Tenant, release func()) (context.Context, func(), error) {
	tenantCtx, cleanup, err := m.bootstrap(ctx, tenant)
	if err != nil {
		release()
		return nil, nil, err
	}
	var once sync.Once
	return tenantCtx, func() {
		once.Do(func() {
			cleanup()
			release()
		})
	}, nil
}

// bootstrap runs every configured Bootstrapper for tenant and returns the
// derived context plus a cleanup that undoes them in reverse order. When a
// Bootstrapper fails, the ones that already ran are cleaned up first.
func (m *Manager) bootstrap(ctx context.Context, tenant Tenant) (context.Context, func(), error) {
	var cleanups []func()
	cleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}

	currentCtx := ctx
	for _, b := range m.bootstrappers() {
		nextCtx, done, err := b.Bootstrap(currentCtx, tenant)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		if nextCtx != nil {
			currentCtx = nextCtx
		}
		if done != nil {
			cleanups = append(cleanups, done)
		}
	}
	return currentCtx, cleanup, nil
}

// bootstrappers returns the configured Config.Bootstrappers.
func (m *Manager) bootstrappers() []Bootstrapper {
	out := make([]Bootstrapper, 0, len(m.config.Bootstrappers))
	for _, b := range m.config.Bootstrappers {
		if b != nil {
			out = append(out, b)
		}
	}
	return out
}
