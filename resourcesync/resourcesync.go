// Package resourcesync propagates a change of a shared record (a central
// user's e-mail, a shared catalogue item) into tenant databases.
//
// It is a plain helper package: importing it is all it takes, and an
// application that never imports it carries none of it.
package resourcesync

import (
	"context"

	tenantcore "github.com/beratkara/tenant-core"
)

type syncingKey struct{}

// Synced is dispatched after a resource was applied to every target tenant.
type Synced struct {
	Resource string
	GlobalID string
	Tenants  []string
}

// Syncing reports whether ctx is inside a [Sync] callback. Model hooks and
// listeners check it so a change synced into a tenant does not sync back.
func Syncing(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	active, _ := ctx.Value(syncingKey{}).(bool)
	return active
}

// Sync runs apply in each of tenantIDs (every active tenant when empty), with
// [Syncing] true inside the callback, then dispatches [Synced]. Called from
// inside another Sync it does nothing, which breaks sync loops.
func Sync(ctx context.Context, resource, globalID string, tenantIDs []string, apply func(tenantCtx context.Context, tenant tenantcore.Tenant) error) error {
	if Syncing(ctx) {
		return nil
	}
	central := tenantcore.Central(ctx)
	var synced []string
	err := tenantcore.From(ctx).RunForMultiple(central, tenantIDs, func(tenantCtx context.Context, tenant tenantcore.Tenant) error {
		if err := apply(context.WithValue(tenantCtx, syncingKey{}, true), tenant); err != nil {
			return err
		}
		synced = append(synced, tenant.ID)
		return nil
	})
	if err != nil {
		return err
	}
	tenantcore.Dispatch(central, Synced{Resource: resource, GlobalID: globalID, Tenants: synced})
	return nil
}
