package tenantcore_test

import (
	"context"
	"errors"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
)

// sharedFixture starts an application in SharedSchema mode with an invoices
// table owned by tenants.
func sharedFixture(t *testing.T) *fixture {
	t.Helper()
	return start(t, func(o *tenantcore.Config) {
		o.Isolation = tenantcore.SharedSchema{}
		o.Migrations = []db.Migration{{Name: "2026_12_03_000100_create_invoices", Run: func(ctx context.Context) error {
			return schema.Create(ctx, "invoices", func(t *schema.Blueprint) {
				t.ID()
				tenantcore.AddTenantColumn(t)
				t.String("number")
				t.BigInteger("amount")
			})
		}}}
	})
}

func createInvoice(t *testing.T, f *fixture, tenant, number string) int64 {
	t.Helper()
	var id int64
	err := f.manager.Run(f.ctx, tenant, func(ctx context.Context) error {
		inv := Invoice{Number: number}
		err := tenantcore.Create(ctx, &inv)
		id = inv.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestUpdateRejectsStructPointingAtAnotherTenantsRow(t *testing.T) {
	f := sharedFixture(t)
	f.mustCall("tenant-core:create", "acme")
	f.mustCall("tenant-core:create", "beta")
	betaID := createInvoice(t, f, "beta", "B1")

	err := f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
		spoof := Invoice{ID: betaID, Owned: tenantcore.Owned{TenantID: "acme"}}
		return tenantcore.Update(ctx, &spoof, db.Values{"number": "HACKED"})
	})
	if !errors.Is(err, tenantcore.ErrCrossTenant) {
		t.Fatalf("Update err = %v, want ErrCrossTenant", err)
	}
	_ = f.manager.Run(f.ctx, "beta", func(ctx context.Context) error {
		if inv, _ := tenantcore.Find[Invoice](ctx, betaID); inv.Number != "B1" {
			t.Fatalf("beta's invoice became %q", inv.Number)
		}
		return nil
	})
}

func TestScopeAppliedLastContainsEarlierOrWhere(t *testing.T) {
	f := sharedFixture(t)
	f.mustCall("tenant-core:create", "acme")
	f.mustCall("tenant-core:create", "beta")
	createInvoice(t, f, "beta", "B1")

	_ = f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
		rows, err := model.Query[Invoice]().
			WhereEq("number", "none").
			OrWhereEq("number", "B1").
			Scope(tenantcore.Scope[Invoice](ctx)).
			Get(ctx)
		if err != nil || len(rows) != 0 {
			t.Fatalf("rows = %v, err = %v; want none of beta's rows", rows, err)
		}
		return nil
	})
}

func TestFirstOrCreateNeverReturnsAnotherTenantsRow(t *testing.T) {
	f := sharedFixture(t)
	f.mustCall("tenant-core:create", "acme")
	f.mustCall("tenant-core:create", "beta")
	createInvoice(t, f, "beta", "SHARED-NO")

	_ = f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
		inv, created, err := tenantcore.FirstOrCreate[Invoice](ctx, db.Values{"number": "SHARED-NO"}, db.Values{"amount": 5})
		if err != nil || !created || inv.TenantID != "acme" {
			t.Fatalf("FirstOrCreate = %+v, created=%v, err=%v", inv, created, err)
		}
		return nil
	})
}

func TestHTTPLeaseIsReleasedAfterTheResponse(t *testing.T) {
	f := start(t, nil)
	f.mustCall("tenant-core:create", "acme", "acme.test")
	check(t, f.get("acme.test", "/note"), 200, "acme")
	if st := f.manager.PoolStats(); st.Active != 0 || st.Open != 1 {
		t.Fatalf("pool stats after request = %+v, want 1 open and 0 active", st)
	}
}

func TestDestructiveCommandsRequireForceWithoutATerminal(t *testing.T) {
	f := start(t, nil)
	f.mustCall("tenant-core:create", "acme")
	if _, err := f.call("tenant-core:delete", "acme"); err == nil {
		t.Fatal("delete ran without confirmation")
	}
	if _, err := f.manager.Find(f.ctx, "acme"); err != nil {
		t.Fatalf("tenant vanished: %v", err)
	}
	f.mustCall("tenant-core:delete", "--force", "acme")
}

func TestSeedersRunInOneTenantTransaction(t *testing.T) {
	f := start(t, func(o *tenantcore.Config) {
		o.Seeders = []tenantcore.Seeder{
			{Name: "app:first", Run: func(ctx context.Context, _ tenantcore.Tenant) error {
				_, err := db.Exec(ctx, "insert into notes(id, body) values (2, 'seeded')")
				return err
			}},
			{Name: "app:broken", Run: func(context.Context, tenantcore.Tenant) error {
				return errors.New("boom")
			}},
		}
	})
	f.mustCall("tenant-core:create", "acme")
	if err := f.manager.Seed(f.ctx, "acme"); err == nil {
		t.Fatal("Seed succeeded despite a failing seeder")
	}
	_ = f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
		n, err := db.Table("notes").WhereEq("id", 2).Count(ctx)
		if err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("first seeder's row survived the rollback")
		}
		return nil
	})
	if err := f.manager.Seed(f.ctx, "acme", "app:first"); err != nil {
		t.Fatal(err)
	}
}

func TestEnteringAnotherTenantInsideATransactionIsRefused(t *testing.T) {
	f := start(t, nil)
	f.mustCall("tenant-core:create", "acme")
	f.mustCall("tenant-core:create", "beta")
	err := db.Transaction(f.ctx, func(tx context.Context) error {
		return f.manager.ForEach(tx, func(context.Context, tenantcore.Tenant) error { return nil })
	})
	if !errors.Is(err, tenantcore.ErrTransactionSwitch) {
		t.Fatalf("ForEach inside a transaction: %v", err)
	}
}
