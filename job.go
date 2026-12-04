package tenantcore

import (
	"context"
	"errors"
	"time"

	"go.laravel.com/log"

	"go.laravel.com/queue"
)

// Job is embedded in queued Laravel job structs so workers automatically enter
// the target tenant's context before executing Handle.
//
// Because Laravel deserializes job payload fields before running job middleware,
// store primary keys (such as OrderID int64) in the job struct and load tenant
// models inside Handle rather than serializing full model structs.
type Job struct {
	TenantID string `json:"tenant_id"`
}

// NewJob constructs a Job bound to tenantID.
func NewJob(tenantID string) Job {
	return Job{TenantID: tenantID}
}

// JobFrom constructs a Job from the active tenant in ctx, returning ErrNoTenant
// if ctx is not inside a tenant scope.
func JobFrom(ctx context.Context) (Job, error) {
	id, ok := Current(ctx)
	if !ok {
		return Job{}, ErrNoTenant
	}
	return Job{TenantID: id}, nil
}

// MustJobFrom constructs a Job from the active tenant in ctx and panics with
// ErrNoTenant if ctx has no active tenant.
func MustJobFrom(ctx context.Context) Job {
	job, err := JobFrom(ctx)
	if err != nil {
		panic(err)
	}
	return job
}

// Middleware returns the queue middleware that enters TenantID's context for
// the duration of the job execution. If an embedding job defines its own
// Middleware method, prepend j.Job.Middleware() so later middleware runs inside
// the tenant scope.
//
// A job without a tenant, or for a tenant that no longer exists, fails at
// once instead of being retried. A job for a pending or suspended tenant is
// released back onto the queue to run again later.
func (j Job) Middleware() []queue.Middleware {
	return []queue.Middleware{enterTenantJob(func(context.Context) string { return j.TenantID })}
}

// TenantMiddleware returns queue middleware that enters the tenant that was
// active when the job was dispatched. tenant-core stores the tenant ID as a
// log context value, which Laravel carries from the dispatching context into
// every queued job, listener, mail, and notification, so jobs need no
// TenantID field:
//
//	func (SendInvoice) Middleware() []queue.Middleware {
//		return []queue.Middleware{tenantcore.TenantMiddleware()}
//	}
func TenantMiddleware() queue.Middleware {
	return enterTenantJob(func(ctx context.Context) string {
		value, ok := log.Value(ctx, "tenant_id")
		if !ok {
			return ""
		}
		return value.String()
	})
}

// RetryDelay is how long a job for a pending or suspended tenant waits
// before it runs again.
var RetryDelay = time.Minute

func enterTenantJob(tenantOf func(context.Context) string) queue.Middleware {
	return func(ctx context.Context, next func(context.Context) error) error {
		tenantID := tenantOf(ctx)
		if tenantID == "" {
			return queue.Fail(ErrNoTenant)
		}
		err := From(ctx).Run(Central(ctx), tenantID, next)
		switch {
		case errors.Is(err, ErrNotFound):
			return queue.Fail(err)
		case errors.Is(err, ErrPending), errors.Is(err, ErrSuspended):
			return queue.Release(RetryDelay)
		default:
			return err
		}
	}
}
