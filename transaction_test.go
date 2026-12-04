package tenantcore_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

var errBoom = errors.New("boom")

// eachIsolation runs body against an application in each isolation mode, with
// tenants acme and beta and an empty invoices table.
func eachIsolation(t *testing.T, body func(t *testing.T, f *fixture)) {
	modes := map[string]func(dir string) tenantcore.Isolation{
		"SeparateDatabase": func(dir string) tenantcore.Isolation {
			return tenantcore.SeparateDatabase{Database: tenantcore.SQLiteFilePerTenant(dir)}
		},
		"SeparateSchema": func(string) tenantcore.Isolation {
			return tenantcore.SeparateSchema{}
		},
		"SharedSchema": func(string) tenantcore.Isolation {
			return tenantcore.SharedSchema{}
		},
	}
	for name, iso := range modes {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := startAt(t, dir, func(o *tenantcore.Config) {
				o.Isolation = iso(filepath.Join(dir))
				o.Migrations = []db.Migration{{Name: "2026_12_03_000100_create_invoices", Run: func(ctx context.Context) error {
					return schema.Create(ctx, "invoices", func(t *schema.Blueprint) {
						t.ID()
						tenantcore.AddTenantColumn(t)
						t.String("number")
						t.BigInteger("amount")
					})
				}}}
			})
			f.mustCall("tenant-core:create", "acme")
			f.mustCall("tenant-core:create", "beta")
			body(t, f)
		})
	}
}

// numbers returns the invoice numbers of tenant in id order.
func numbers(t *testing.T, f *fixture, tenant string) []string {
	t.Helper()
	var out []string
	err := f.manager.Run(f.ctx, tenant, func(ctx context.Context) error {
		items, err := tenantcore.Query[Invoice](ctx).OrderBy("id").Get(ctx)
		for _, inv := range items {
			out = append(out, inv.Number)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func create(ctx context.Context, number string) error {
	return tenantcore.Create(ctx, &Invoice{Number: number})
}

func wantNumbers(t *testing.T, f *fixture, tenant string, want ...string) {
	t.Helper()
	got := numbers(t, f, tenant)
	if len(got) != len(want) {
		t.Fatalf("%s invoices = %v, want %v", tenant, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s invoices = %v, want %v", tenant, got, want)
		}
	}
}

func TestTransactionCommitsAndRollsBack(t *testing.T) {
	eachIsolation(t, func(t *testing.T, f *fixture) {
		run := func(fn func(ctx context.Context) error) error {
			return f.manager.Run(f.ctx, "acme", fn)
		}

		// Commit.
		if err := run(func(ctx context.Context) error {
			return tenantcore.Transaction(ctx, func(ctx context.Context) error {
				return errors.Join(create(ctx, "A1"), create(ctx, "A2"))
			})
		}); err != nil {
			t.Fatal(err)
		}

		// An error rolls back.
		err := run(func(ctx context.Context) error {
			return tenantcore.Transaction(ctx, func(ctx context.Context) error {
				if err := create(ctx, "lost"); err != nil {
					return err
				}
				return errBoom
			})
		})
		if !errors.Is(err, errBoom) {
			t.Fatalf("Transaction = %v, want errBoom", err)
		}

		// A panic rolls back and is re-raised.
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("panic was swallowed")
				}
			}()
			_ = run(func(ctx context.Context) error {
				return tenantcore.Transaction(ctx, func(ctx context.Context) error {
					_ = create(ctx, "lost-panic")
					panic("boom")
				})
			})
		}()

		wantNumbers(t, f, "acme", "A1", "A2")
		wantNumbers(t, f, "beta")
	})
}

func TestNestedTransactionIsASavepoint(t *testing.T) {
	eachIsolation(t, func(t *testing.T, f *fixture) {
		err := f.manager.RunInTransaction(f.ctx, "acme", func(ctx context.Context) error {
			if err := create(ctx, "outer"); err != nil {
				return err
			}
			inner := tenantcore.Transaction(ctx, func(ctx context.Context) error {
				_ = create(ctx, "inner")
				return errBoom
			})
			if !errors.Is(inner, errBoom) {
				t.Fatalf("inner = %v", inner)
			}
			return create(ctx, "after")
		})
		if err != nil {
			t.Fatal(err)
		}
		wantNumbers(t, f, "acme", "outer", "after")
	})
}

func TestBeginCommitRollback(t *testing.T) {
	eachIsolation(t, func(t *testing.T, f *fixture) {
		err := f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
			tx, err := tenantcore.Begin(ctx)
			if err != nil {
				return err
			}
			if err := create(tx.Context(), "kept"); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			if err := tx.Rollback(); err != nil {
				t.Fatalf("Rollback after Commit = %v, want nil", err)
			}

			tx, err = tenantcore.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if id, _ := tenantcore.Current(tx.Context()); id != "acme" {
				t.Fatalf("Tx.Context lost the tenant: %q", id)
			}
			return create(tx.Context(), "dropped")
		})
		if err != nil {
			t.Fatal(err)
		}
		wantNumbers(t, f, "acme", "kept")
	})
}

func TestAfterCommitWaitsForTheOutermostCommit(t *testing.T) {
	eachIsolation(t, func(t *testing.T, f *fixture) {
		var fired []string
		record := func(name string) func(context.Context) error {
			return func(ctx context.Context) error {
				if db.InTransaction(ctx) {
					t.Errorf("%s ran inside the transaction", name)
				}
				fired = append(fired, name)
				return nil
			}
		}

		err := f.manager.RunInTransaction(f.ctx, "acme", func(ctx context.Context) error {
			_ = tenantcore.Transaction(ctx, func(ctx context.Context) error {
				return tenantcore.AfterCommit(ctx, record("savepoint"))
			})
			_ = tenantcore.Transaction(ctx, func(ctx context.Context) error {
				_ = tenantcore.AfterCommit(ctx, record("rolled-back-savepoint"))
				return errBoom
			})
			if len(fired) != 0 {
				t.Fatalf("AfterCommit ran before the outer commit: %v", fired)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		_ = f.manager.RunInTransaction(f.ctx, "acme", func(ctx context.Context) error {
			_ = tenantcore.AfterCommit(ctx, record("rolled-back"))
			return errBoom
		})

		if len(fired) != 1 || fired[0] != "savepoint" {
			t.Fatalf("fired = %v, want [savepoint]", fired)
		}
	})
}

func TestTransactionNeedsATenant(t *testing.T) {
	f := start(t, nil)
	if err := tenantcore.Transaction(f.ctx, func(context.Context) error { return nil }); !errors.Is(err, tenantcore.ErrNoTenant) {
		t.Fatalf("Transaction outside a tenant = %v, want ErrNoTenant", err)
	}
	if _, err := tenantcore.Begin(f.ctx); !errors.Is(err, tenantcore.ErrNoTenant) {
		t.Fatalf("Begin outside a tenant = %v, want ErrNoTenant", err)
	}
}

func TestCentralTransactionRollsBackCatalogueWrites(t *testing.T) {
	f := start(t, nil)
	f.mustCall("tenant-core:create", "acme")
	err := tenantcore.CentralTransaction(f.ctx, func(ctx context.Context) error {
		if _, err := f.manager.UpdateName(ctx, "acme", "Renamed"); err != nil {
			return err
		}
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	tenant, err := f.manager.Find(f.ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if tenant.Name == "Renamed" {
		t.Fatal("central write survived the rollback")
	}
}

func TestOnProvisionRunsInATenantTransaction(t *testing.T) {
	f := start(t, func(o *tenantcore.Config) {
		o.OnProvision = func(ctx context.Context, tenant tenantcore.Tenant) error {
			if !db.InTransaction(ctx) {
				t.Error("OnProvision ran outside a transaction")
			}
			return nil
		}
	})
	f.mustCall("tenant-core:create", "acme")
}
