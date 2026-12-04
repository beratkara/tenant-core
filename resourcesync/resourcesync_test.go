package resourcesync_test

import (
	"context"
	"slices"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/internal/testapp"
	"github.com/beratkara/tenant-core/resourcesync"
	laravel "go.laravel.com"
)

func TestSyncVisitsEveryTenantOnceAndStopsLoops(t *testing.T) {
	tenancy := testapp.Tenancy(t)
	client := testapp.New(t, []laravel.Package{tenancy})
	client.Command("tenant-core:create acme").AssertSuccessful()
	client.Command("tenant-core:create beta").AssertSuccessful()
	ctx := client.Context()

	var visited []string
	err := resourcesync.Sync(ctx, "user", "42", nil, func(tenantCtx context.Context, tenant tenantcore.Tenant) error {
		if !resourcesync.Syncing(tenantCtx) {
			t.Error("Syncing is false inside the callback")
		}
		if id, _ := tenantcore.Current(tenantCtx); id != tenant.ID {
			t.Errorf("callback runs in %q, want %q", id, tenant.ID)
		}
		visited = append(visited, tenant.ID)
		// A sync started from inside a sync does nothing.
		return resourcesync.Sync(tenantCtx, "user", "42", nil, func(context.Context, tenantcore.Tenant) error {
			t.Error("nested sync ran")
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(visited, []string{"acme", "beta"}) {
		t.Fatalf("visited %v", visited)
	}
	if resourcesync.Syncing(ctx) {
		t.Fatal("Syncing leaked out of the callbacks")
	}
}
