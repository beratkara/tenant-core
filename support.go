package tenantcore

import (
	"context"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/event"
)

// now reads the application clock (so laraveltest.Travel and Freeze control
// tenant-core's timestamps), falling back to the wall clock when ctx carries
// no application.
func clockNow(ctx context.Context) time.Time {
	if !hasApplication(ctx) {
		return time.Now().UTC()
	}
	return date.Now(ctx).UTC()
}

// hasApplication reports whether ctx carries a Laravel application scope.
func hasApplication(ctx context.Context) bool {
	return ctx != nil && safeAppConfig(ctx) != nil
}

// dispatchEvent dispatches payload through go.laravel.com/event. Inside a
// database transaction the framework defers delivery until commit. A listener
// error is reported to the application's error reporter instead of failing the
// tenant operation that already succeeded.
func dispatchEvent(ctx context.Context, payload any) {
	if !hasApplication(ctx) {
		return
	}
	if err := event.Dispatch(ctx, payload); err != nil {
		laravel.Report(ctx, err)
	}
}

// afterCommit runs fn once the transaction carried by ctx commits, or
// immediately when ctx is not inside a transaction. Rolled back transactions
// discard fn.
func afterCommit(ctx context.Context, fn func(ctx context.Context)) {
	if ctx == nil || !db.InTransaction(ctx) {
		fn(ctx)
		return
	}
	if err := db.AfterCommit(ctx, func(outside context.Context) error {
		fn(outside)
		return nil
	}); err != nil {
		// The transaction already ended; invalidate now rather than never.
		fn(db.Outside(ctx))
	}
}

// invalidate drops tenants and hosts from the catalogue cache once the
// central transaction carried by ctx commits.
func (m *Manager) invalidate(ctx context.Context, tenantIDs []string, hosts ...string) {
	afterCommit(ctx, func(ctx context.Context) {
		m.cache.invalidate(ctx, tenantIDs, hosts)
	})
}
