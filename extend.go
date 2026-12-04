package tenantcore

import (
	"context"
	"time"
)

// Helpers for packages that extend tenant-core, such as modules and
// impersonation. They are installed beside the Manager in
// laravel.Options.Packages and reach it with From(ctx).

// CentralWriter returns ctx bound to the writer connection of the central
// database, keeping any central transaction ctx already carries. Features use
// it for their own central tables.
func CentralWriter(ctx context.Context) context.Context {
	return centralWriter(ctx)
}

// Now returns the application clock in UTC (so laraveltest.Travel and Freeze
// apply), or the wall clock when ctx carries no application.
func Now(ctx context.Context) time.Time {
	return clockNow(ctx)
}

// Dispatch dispatches an event through go.laravel.com/event. Inside a
// transaction delivery waits for the commit; a listener error is reported
// instead of returned, because the operation it follows already succeeded.
func Dispatch(ctx context.Context, payload any) {
	dispatchEvent(ctx, payload)
}

// RandomToken returns a cryptographically random hex string of byteLen bytes.
func RandomToken(byteLen int) string {
	return randomHexToken(byteLen)
}
