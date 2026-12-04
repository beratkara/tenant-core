package tenantcore_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	_ "github.com/mattn/go-sqlite3"
	"go.laravel.com/db"
	"go.laravel.com/queue"
)

func TestProvisionedDomainsServeIsolatedModelsAndSessions(t *testing.T) {
	f := start(t, nil)
	f.mustCall("tenant-core:create", "acme", "acme.test")
	f.mustCall("tenant-core:create", "beta", "beta.test")
	f.mustCall("tenant-core:create", "acme", "CUSTOM.EXAMPLE.")
	f.mustCall("tenant-core:migrate", "acme", "beta")
	check(t, f.get("custom.example:8000", "/note"), 200, "acme")
	check(t, f.get("central.test", "/note"), 404, "")
	check(t, f.get("central.test", "/admin"), 200, "central")
	check(t, f.get("beta.test", "/admin"), 404, "")
	check(t, f.get("missing.test", "/note"), 404, "")

	var wg sync.WaitGroup
	for range 8 {
		for _, id := range []string{"acme", "beta"} {
			wg.Go(func() { check(t, f.get(id+".test", "/note"), 200, id) })
		}
	}
	wg.Wait()

	first := f.get("acme.test", "/visit")
	check(t, first, 200, "")
	cookies := first.Result().Cookies()
	check(t, f.get("acme.test", "/visit", cookies...), 200, "acme")
	check(t, f.get("beta.test", "/visit", cookies...), 200, "")
	check(t, f.get("acme.test", "/visit", cookies...), 200, "acme")

	if _, err := f.call("tenant-core:create", "other", "acme.test"); !errors.Is(err, tenantcore.ErrDomainTaken) {
		t.Fatalf("domain conflict: %v", err)
	}
	n, err := db.SelectOne[int](f.ctx, "select count(*) from tenant_core_tenants")
	if err != nil || n != 2 {
		t.Fatalf("catalogue after conflict: %d, %v", n, err)
	}
}

func TestWorkerProcessesTwoTenantJobsThenACentralJob(t *testing.T) {
	f := start(t, nil)
	for _, id := range []string{"acme", "beta"} {
		f.mustCall("tenant-core:create", id, id+".test")
		check(t, f.get(id+".test", "/enqueue"), 200, "queued")
	}
	if _, err := queue.Dispatch(f.ctx, CountTenants{}); err != nil {
		t.Fatal(err)
	}
	w, err := queue.From(f.ctx).Worker("database")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		job, err := w.Reserve(f.ctx, []string{"default"})
		if err != nil || job == nil {
			t.Fatalf("reserve %d: %v, %v", i, job, err)
		}
		result, err := w.Process(f.ctx, job)
		if err != nil || result.Outcome != queue.Succeeded {
			t.Fatalf("worker: %+v, %v", result, err)
		}
		if i == 0 {
			check(t, f.get("beta.test", "/note"), 200, "beta")
		}
	}
	check(t, f.get("acme.test", "/note"), 200, "acme/done")
	check(t, f.get("beta.test", "/note"), 200, "beta/done")
	n, err := db.SelectOne[int](f.ctx, "select total from counts")
	if err != nil || n != 2 {
		t.Fatalf("central result: %d, %v", n, err)
	}
}

func TestInterruptedProvisioningResumesThroughCLI(t *testing.T) {
	var failed atomic.Bool
	f := start(t, func(c *tenantcore.Config) {
		c.Migrations = append(c.Migrations, db.Migration{Name: "finish_setup", Run: func(ctx context.Context) error {
			if !failed.Swap(true) {
				return errors.New("interrupted")
			}
			return nil
		}})
	})
	if _, err := f.call("tenant-core:create", "acme", "acme.test"); err == nil {
		t.Fatal("expected interrupted migration")
	}
	check(t, f.get("acme.test", "/note"), 503, "")
	if status := f.mustCall("tenant-core:status", "acme"); !strings.Contains(status, "pending") {
		t.Fatal(status)
	}
	f.mustCall("tenant-core:create", "acme", "acme.test")
	check(t, f.get("acme.test", "/note"), 200, "acme")
	if status := f.mustCall("tenant-core:status", "acme"); !strings.Contains(status, "finish_setup") {
		t.Fatal(status)
	}
}

func TestPoolPressureLeavesInFlightTenantAndTransactionIntact(t *testing.T) {
	f := start(t, func(c *tenantcore.Config) { c.MaxPools = 1 })
	f.mustCall("tenant-core:create", "acme", "acme.test")
	f.mustCall("tenant-core:create", "beta", "beta.test")

	rollback := errors.New("discard edit")
	err := f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
		check(t, f.get("beta.test", "/note"), 503, "")
		n, err := db.SelectOne[int](tenantcore.Central(ctx), "select count(*) from tenant_core_domains")
		if err != nil || n != 2 {
			t.Fatalf("central catalogue: %d, %v", n, err)
		}

		return db.Transaction(ctx, func(tx context.Context) error {
			err := f.manager.Run(tx, "acme", func(tx context.Context) error {
				_, err := db.Exec(tx, "update notes set body = ?", "temporary")
				return err
			})
			if err != nil {
				return err
			}
			return rollback
		})
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	check(t, f.get("beta.test", "/note"), 200, "beta")
	check(t, f.get("acme.test", "/note"), 200, "acme")
}

func TestConcurrentSignupPublishesOneTenantAndOneSchema(t *testing.T) {
	f := start(t, nil)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if err := f.manager.Create(f.ctx, "acme", "acme.test"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check(t, f.get("acme.test", "/note"), 200, "acme")
	if status := f.mustCall("tenant-core:migrate"); !strings.Contains(status, "acme: 0 applied") {
		t.Fatal(status)
	}
	n, err := db.SelectOne[int](f.ctx, "select count(*) from tenant_core_tenants")
	if err != nil || n != 1 {
		t.Fatalf("central tenant count: %d, %v", n, err)
	}
}

func TestReleaseMigratesSelectedTenantsBeforeFleetRollout(t *testing.T) {
	dir := t.TempDir()
	t.Run("original release", func(t *testing.T) {
		f := startAt(t, dir, nil)
		f.mustCall("tenant-core:create", "acme", "acme.test")
		f.mustCall("tenant-core:create", "beta", "beta.test")
	})

	release := startAt(t, dir, func(c *tenantcore.Config) {
		c.Migrations = append(c.Migrations, db.Migration{
			Name: "upgrade_notes",
			Run: func(ctx context.Context) error {
				_, err := db.Exec(ctx, "update notes set body = body || '/v2'")
				return err
			},
		})
	})
	release.mustCall("tenant-core:migrate", "acme")
	check(t, release.get("acme.test", "/note"), 200, "acme/v2")
	check(t, release.get("beta.test", "/note"), 200, "beta")
	if status := release.mustCall("tenant-core:status", "beta"); !strings.Contains(status, "upgrade_notes: pending") {
		t.Fatal(status)
	}
	release.mustCall("tenant-core:migrate")
	check(t, release.get("acme.test", "/note"), 200, "acme/v2")
	check(t, release.get("beta.test", "/note"), 200, "beta/v2")
}
