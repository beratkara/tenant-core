package tenantcore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/beratkara/tenant-core/internal/testapp"

	tenantcore "github.com/beratkara/tenant-core"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"
)

// Invoice is a portable tenant model embedding tenantcore.Owned so the exact
// same struct, queries, jobs, and routes run unchanged across SeparateDatabase,
// SeparateSchema, and SharedSchema modes.
type Invoice struct {
	ID int64 `json:"id"`
	tenantcore.Owned
	Number string `json:"number"`
	Amount int64  `json:"amount"`
}

type MarkInvoicePaid struct {
	tenantcore.Job
	InvoiceID int64 `json:"invoice_id"`
}

func (j MarkInvoicePaid) Handle(ctx context.Context) error {
	inv, err := tenantcore.Find[Invoice](ctx, j.InvoiceID)
	if err != nil {
		return err
	}
	return model.Update(ctx, &inv, db.Values{"number": inv.Number + ":paid"})
}

func TestAllThreeIsolationModesIsolateDataSessionsJobsAndDeletes(t *testing.T) {
	cases := []struct {
		name     string
		mode     tenantcore.IsolationMode
		iso      func(dir string) tenantcore.Isolation
		verifyFS func(t *testing.T, dir string)
	}{
		{
			name: "SeparateDatabase",
			mode: tenantcore.ModeSeparateDatabase,
			iso: func(dir string) tenantcore.Isolation {
				return tenantcore.SeparateDatabase{
					Database:     tenantcore.SQLiteFilePerTenant(dir),
					DropOnDelete: true,
					MaxPools:     8,
				}
			},
			verifyFS: func(t *testing.T, dir string) {
				if _, err := os.Stat(filepath.Join(dir, "acme.sqlite")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected acme.sqlite to be removed after Delete, got err=%v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "beta.sqlite")); err != nil {
					t.Fatalf("expected beta.sqlite to remain intact, got err=%v", err)
				}
			},
		},
		{
			name: "SeparateSchema",
			mode: tenantcore.ModeSeparateSchema,
			iso: func(_ string) tenantcore.Isolation {
				return tenantcore.SeparateSchema{
					DropOnDelete: true,
					MaxPools:     8,
				}
			},
			verifyFS: func(t *testing.T, dir string) {
				if _, err := os.Stat(filepath.Join(dir, "catalog.tenant_acme.sqlite")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected acme schema file to be removed after Delete, got err=%v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "catalog.tenant_beta.sqlite")); err != nil {
					t.Fatalf("expected beta schema file to remain intact, got err=%v", err)
				}
			},
		},
		{
			name: "SharedSchema",
			mode: tenantcore.ModeSharedSchema,
			iso: func(_ string) tenantcore.Isolation {
				return tenantcore.SharedSchema{
					Column:      "tenant_id",
					PurgeTables: []string{"invoices"},
				}
			},
			verifyFS: func(*testing.T, string) {},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := laraveltest.Config()
			cfg.Database.URL = "sqlite:" + filepath.Join(dir, "catalog.sqlite")
			cfg.Queue.Default = "database"

			manager := tenantcore.New(tenantcore.Config{
				CentralHosts: []string{"central.test"},
				Drivers:      []db.Driver{testapp.Driver{}},
				Isolation:    tc.iso(dir),
				Migrations: []db.Migration{
					{
						Name: "2026_12_03_000100_create_invoices",
						Run: func(ctx context.Context) error {
							return schema.Create(ctx, "invoices", func(table *schema.Blueprint) {
								table.ID()
								tenantcore.AddTenantColumn(table)
								table.String("number")
								table.BigInteger("amount")
							})
						},
					},
				},
				OnProvision: func(ctx context.Context, tenant tenantcore.Tenant) error {
					return tenantcore.Create(ctx, &Invoice{
						Number: "INV-" + tenant.ID + "-1",
						Amount: 100,
					})
				},
			})

			if manager.Mode() != tc.mode {
				t.Fatalf("Mode() = %q, want %q", manager.Mode(), tc.mode)
			}

			app, err := laravel.New(laravel.Options{
				Config:   cfg,
				Drivers:  []db.Driver{testapp.Driver{}},
				Packages: []laravel.Package{manager},
				Jobs:     []any{MarkInvoicePaid{}},
				Migrations: []db.Migration{
					{Name: "0001_central_jobs", Run: queue.CreateTables},
				},
				Routes: laravel.Routes{
					Web: func(router *routing.Router, _ *config.Config) {
						tenantRoutes := router.Middleware(tenantcore.TenantOnly{})

						tenantRoutes.Get("/invoices", func(r *web.Request) *web.Response {
							items, err := tenantcore.Query[Invoice](r).OrderBy("id").Get(r)
							if err != nil {
								return web.Fail(err)
							}
							if len(items) == 0 {
								return web.Text("empty")
							}
							return web.Text(items[0].Number)
						})

						tenantRoutes.Get("/session", func(r *web.Request) *web.Response {
							prev, _ := r.Session().Get("who").(string)
							r.Session().Put("who", tenantcore.MustCurrent(r))
							return web.Text(prev)
						})

						tenantRoutes.Get("/pay", func(r *web.Request) *web.Response {
							first, err := tenantcore.Query[Invoice](r).OrderBy("id").First(r)
							if err != nil {
								return web.Fail(err)
							}
							_, err = queue.Dispatch(r, MarkInvoicePaid{
								Job:       tenantcore.MustJobFrom(r),
								InvoiceID: first.ID,
							})
							if err != nil {
								return web.Fail(err)
							}
							return web.Text("dispatched")
						})
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := errors.Join(manager.Close(), app.Close()); err != nil {
					t.Error(err)
				}
			})

			f := &fixture{t: t, app: app, manager: manager, ctx: app.Context(t.Context())}
			f.mustCall("migrate", "--force")
			f.mustCall("tenant-core:create", "acme", "acme.test")
			f.mustCall("tenant-core:create", "beta", "beta.test")

			// 1. Seeded data is strictly isolated per tenant.
			check(t, f.get("acme.test", "/invoices"), 200, "INV-acme-1")
			check(t, f.get("beta.test", "/invoices"), 200, "INV-beta-1")

			// 2. Browser sessions never leak across tenants even when replaying cookies.
			firstResp := f.get("acme.test", "/session")
			check(t, firstResp, 200, "")
			acmeCookies := firstResp.Result().Cookies()
			check(t, f.get("acme.test", "/session", acmeCookies...), 200, "acme")
			check(t, f.get("beta.test", "/session", acmeCookies...), 200, "")
			check(t, f.get("acme.test", "/session", acmeCookies...), 200, "acme")

			// 3. Queued tenant jobs mutate only their target tenant's rows.
			check(t, f.get("acme.test", "/pay"), 200, "dispatched")
			worker, err := queue.From(f.ctx).Worker("database")
			if err != nil {
				t.Fatal(err)
			}
			job, err := worker.Reserve(f.ctx, []string{"default"})
			if err != nil || job == nil {
				t.Fatalf("reserve job: %v, %v", job, err)
			}
			res, err := worker.Process(f.ctx, job)
			if err != nil || res.Outcome != queue.Succeeded {
				t.Fatalf("process job: %+v, %v", res, err)
			}

			check(t, f.get("acme.test", "/invoices"), 200, "INV-acme-1:paid")
			check(t, f.get("beta.test", "/invoices"), 200, "INV-beta-1")

			// 4. ForEach visits every active tenant in ID order.
			var visited []string
			err = manager.ForEach(f.ctx, func(ctx context.Context, tenant tenantcore.Tenant) error {
				count, cErr := tenantcore.Table(ctx, "invoices").Count(ctx)
				if cErr != nil {
					return cErr
				}
				if count != 1 {
					t.Errorf("tenant %s invoice count = %d, want 1", tenant.ID, count)
				}
				visited = append(visited, tenant.ID)
				return nil
			})
			if err != nil || len(visited) != 2 || visited[0] != "acme" || visited[1] != "beta" {
				t.Fatalf("ForEach visited=%v, err=%v", visited, err)
			}

			// 5. Session pruning succeeds across all modes.
			f.mustCall("tenant-core:sessions:prune")

			// 6. Deleting acme cleans up its data/schema/database without affecting beta.
			f.mustCall("tenant-core:delete", "--force", "acme")
			check(t, f.get("acme.test", "/invoices"), 404, "")
			check(t, f.get("beta.test", "/invoices"), 200, "INV-beta-1")
			tc.verifyFS(t, dir)
		})
	}
}

func TestSharedSchemaEnforcesRowOwnershipAndDedicatedSharedDB(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "central_catalog.sqlite")

	// Place shared tenant tables on a separate shared SQLite database to verify
	// dual-DB SharedSchema deployments as well.
	manager := tenantcore.New(tenantcore.Config{
		CentralHosts: []string{"central.test"},
		Drivers:      []db.Driver{testapp.Driver{}},
		Isolation: tenantcore.SharedSchema{
			Column: "tenant_id",
			Database: func(_ context.Context) (db.Config, error) {
				return db.Config{URL: "sqlite:" + filepath.Join(dir, "shared_tenants.sqlite")}, nil
			},
			PurgeTables: []string{"invoices"},
		},
		Migrations: []db.Migration{
			{
				Name: "2026_12_03_000100_create_invoices",
				Run: func(ctx context.Context) error {
					return schema.Create(ctx, "invoices", func(table *schema.Blueprint) {
						table.ID()
						tenantcore.AddTenantColumn(table)
						table.String("number")
						table.BigInteger("amount")
					})
				},
			},
		},
	})

	app, err := laravel.New(laravel.Options{
		Config:   cfg,
		Drivers:  []db.Driver{testapp.Driver{}},
		Packages: []laravel.Package{manager},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = manager.Close()
		_ = app.Close()
	})

	ctx := app.Context(t.Context())
	f := &fixture{t: t, app: app, manager: manager, ctx: ctx}
	f.mustCall("migrate", "--force")
	f.mustCall("tenant-core:create", "acme", "acme.test")
	f.mustCall("tenant-core:create", "beta", "beta.test")

	// Queries outside a tenant context fail safely with ErrNoTenant instead of leaking rows.
	if _, err := tenantcore.Query[Invoice](ctx).Get(ctx); !errors.Is(err, tenantcore.ErrNoTenant) {
		t.Fatalf("central Query error = %v, want ErrNoTenant", err)
	}
	if _, err := tenantcore.Table(ctx, "invoices").Count(ctx); !errors.Is(err, tenantcore.ErrNoTenant) {
		t.Fatalf("central Table error = %v, want ErrNoTenant", err)
	}
	if err := tenantcore.Create(ctx, &Invoice{Number: "X", Amount: 1}); !errors.Is(err, tenantcore.ErrNoTenant) {
		t.Fatalf("central Create error = %v, want ErrNoTenant", err)
	}

	var betaInvoice Invoice
	if err := manager.Run(ctx, "beta", func(bCtx context.Context) error {
		betaInvoice = Invoice{Number: "BETA-1", Amount: 250}
		return tenantcore.Create(bCtx, &betaInvoice)
	}); err != nil {
		t.Fatal(err)
	}

	// Verify cross-tenant protections inside acme's scope.
	err = manager.Run(ctx, "acme", func(aCtx context.Context) error {
		// 1. Spoofing TenantID during Create is blocked.
		spoofed := Invoice{Owned: tenantcore.Owned{TenantID: "beta"}, Number: "SPOOF", Amount: 1}
		if cErr := tenantcore.Create(aCtx, &spoofed); !errors.Is(cErr, tenantcore.ErrCrossTenant) {
			t.Fatalf("spoofed Create = %v, want ErrCrossTenant", cErr)
		}

		// 2. Reading Beta's ID via Find returns NotFound.
		if _, fErr := tenantcore.Find[Invoice](aCtx, betaInvoice.ID); !db.IsNotFound(fErr) {
			t.Fatalf("cross-tenant Find = %v, want NotFound", fErr)
		}

		// 3. Updating or deleting Beta's struct inside Acme fails with ErrCrossTenant.
		if uErr := model.Update(aCtx, &betaInvoice, db.Values{"amount": int64(999)}); !errors.Is(uErr, tenantcore.ErrCrossTenant) {
			t.Fatalf("cross-tenant model.Update = %v, want ErrCrossTenant", uErr)
		}
		if dErr := model.Delete(aCtx, &betaInvoice); !errors.Is(dErr, tenantcore.ErrCrossTenant) {
			t.Fatalf("cross-tenant model.Delete = %v, want ErrCrossTenant", dErr)
		}

		// 4. DeleteByKey on Beta's ID affects 0 rows and returns NotFound.
		if dErr := tenantcore.DeleteByKey[Invoice](aCtx, betaInvoice.ID); !db.IsNotFound(dErr) {
			t.Fatalf("cross-tenant DeleteByKey = %v, want NotFound", dErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Beta's invoice remains completely intact.
	if err := manager.Run(ctx, "beta", func(bCtx context.Context) error {
		found, fErr := tenantcore.Find[Invoice](bCtx, betaInvoice.ID)
		if fErr != nil || found.Amount != 250 {
			t.Fatalf("beta invoice after attacks: %+v, %v", found, fErr)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
