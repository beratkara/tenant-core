package tenantcore_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beratkara/tenant-core/internal/testapp"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/impersonation"
	"github.com/beratkara/tenant-core/maintenance"
	"github.com/beratkara/tenant-core/modules"
	"github.com/beratkara/tenant-core/resourcesync"
	"github.com/beratkara/tenant-core/tenantconfig"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/storage"
	"go.laravel.com/web"
)

func TestCentralHostCustomRequestDataHeaderAndMembershipGuard(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "central.sqlite")

	// app.example.test is a CentralHost, yet API
	// routes on it initialize tenancy from a configurable header ("X-Company") or
	// query parameter ("company"), guarded by EnsureMember!
	manager := tenantcore.New(tenantcore.Config{
		CentralHosts: []string{"127.0.0.1", "localhost", "app.example.test"},
		Drivers:      []db.Driver{testapp.Driver{}},
		Isolation: tenantcore.SeparateDatabase{
			Database:     tenantcore.SQLiteFilePerTenant(dir),
			DropOnDelete: true,
		},
		Migrations: []db.Migration{
			{
				Name: "0001_vehicles",
				Run: func(ctx context.Context) error {
					return schema.Create(ctx, "vehicles", func(t *schema.Blueprint) {
						t.ID()
						t.String("plate")
					})
				},
			},
		},
	})

	memberships := map[string]map[string]bool{
		"user-1": {"mine": true},
	}

	app, err := laravel.New(laravel.Options{
		Config:   cfg,
		Drivers:  []db.Driver{testapp.Driver{}},
		Packages: []laravel.Package{manager},
		Routes: laravel.Routes{
			Web: func(router *routing.Router, _ *config.Config) {
				// Central admin route on app.example.test
				router.Middleware(tenantcore.CentralOnly{}).
					Get("/api/admin/summary", func(*web.Request) *web.Response {
						return web.Text("platform-admin")
					})

				// Customer API route group on app.example.test using custom X-Company header
				customerAPI := router.Middleware(
					manager.IdentifyByRequestData(tenantcore.RequestDataOptions{
						Header:     "X-Company",
						QueryParam: "company",
					}),
					manager.EnsureMember(func(r *web.Request, tenant tenantcore.Tenant) (bool, error) {
						userID := r.Header.Get("X-User")
						if userID == "platform-root" {
							return true, nil
						}
						return memberships[userID][tenant.ID], nil
					}),
				)
				customerAPI.Get("/api/customer/vehicles", func(r *web.Request) *web.Response {
					plates, err := db.Select[string](r, "select plate from vehicles order by id")
					if err != nil {
						return web.Fail(err)
					}
					return web.Text(tenantcore.MustCurrent(r) + ":" + strings.Join(plates, ","))
				})
				customerAPI.Options("/api/customer/vehicles", func(*web.Request) *web.Response {
					return web.NoContent()
				})
			},
		},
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
	f.mustCall("tenant-core:create", "mine")
	f.mustCall("tenant-core:create", "theirs")

	_ = manager.Run(ctx, "mine", func(c context.Context) error {
		_, err := db.Exec(c, "insert into vehicles(plate) values (?)", "34ABC01")
		return err
	})
	_ = manager.Run(ctx, "theirs", func(c context.Context) error {
		_, err := db.Exec(c, "insert into vehicles(plate) values (?)", "06XYZ99")
		return err
	})

	do := func(method, urlStr string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, urlStr, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}

	// 1. Central admin route works on app.example.test.
	check(t, do("GET", "http://app.example.test/api/admin/summary", nil), 200, "platform-admin")

	// 2. OPTIONS CORS preflight bypasses X-Company requirement cleanly.
	check(t, do("OPTIONS", "http://app.example.test/api/customer/vehicles", nil), 204, "")

	// 3. Authorized member reads own company's isolated database via X-Company on central host!
	check(t, do("GET", "http://app.example.test/api/customer/vehicles", map[string]string{
		"X-User":    "user-1",
		"X-Company": "mine",
	}), 200, "mine:34ABC01")

	// 4. Query parameter fallback (?company=mine) also works!
	check(t, do("GET", "http://app.example.test/api/customer/vehicles?company=mine", map[string]string{
		"X-User": "user-1",
	}), 200, "mine:34ABC01")

	// 5. Cross-tenant X-Company header from unauthorized user is rejected with 403!
	check(t, do("GET", "http://app.example.test/api/customer/vehicles", map[string]string{
		"X-User":    "user-1",
		"X-Company": "theirs",
	}), 403, "")

	// 6. Platform admin can inspect any company via X-Company!
	check(t, do("GET", "http://app.example.test/api/customer/vehicles", map[string]string{
		"X-User":    "platform-root",
		"X-Company": "theirs",
	}), 200, "theirs:06XYZ99")
}

func TestRollbackOnFailureBeforeDeleteAndAdvancedFeatures(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "central.sqlite")
	cfg.Filesystems.Default = "local"
	cfg.Filesystems.Disks = map[string]config.Disk{
		"local": config.LocalDisk{Root: filepath.Join(dir, "storage")},
	}

	failProvision := true
	var releasedDevicesFor string
	var bootstrapCleanupCount int

	manager := tenantcore.New(tenantcore.Config{
		CentralHosts: []string{"central.test"},
		Drivers:      []db.Driver{testapp.Driver{}},
		Isolation: tenantcore.SeparateDatabase{
			Database:     tenantcore.SQLiteFilePerTenant(dir),
			DropOnDelete: true,
		},
		Bootstrappers: []tenantcore.Bootstrapper{
			tenantconfig.Bootstrapper(map[string]string{
				"vat_rate": "billing.vat_rate",
				"sender":   "mail.sender",
			}),
			tenantcore.BootstrapperFunc(func(ctx context.Context, _ tenantcore.Tenant) (context.Context, func(), error) {
				return ctx, func() { bootstrapCleanupCount++ }, nil
			}),
		},
		Migrations: []db.Migration{
			{
				Name: "0001_catalog_items",
				Run: func(ctx context.Context) error {
					return schema.Create(ctx, "items", func(t *schema.Blueprint) {
						t.ID()
						t.String("sku")
						t.String("title")
					})
				},
			},
		},
		Seeders: []tenantcore.Seeder{{
			Name: "app:items",
			Run: func(ctx context.Context, tenant tenantcore.Tenant) error {
				_, err := db.Exec(ctx, "insert into items(sku, title) values (?, ?)", "SKU-1", "Default-"+tenant.ID)
				return err
			},
		}},
		OnProvision: func(_ context.Context, _ tenantcore.Tenant) error {
			if failProvision {
				return errors.New("hypertable index failed")
			}
			return nil
		},
		BeforeDelete: func(_ context.Context, tenant tenantcore.Tenant) error {
			releasedDevicesFor = tenant.ID
			return nil
		},
	})

	app, err := laravel.New(laravel.Options{
		Config:   cfg,
		Drivers:  []db.Driver{testapp.Driver{}},
		Packages: []laravel.Package{manager, modules.New(), impersonation.New(), maintenance.New()},
		Routes: laravel.Routes{
			Web: func(router *routing.Router, _ *config.Config) {
				tRoutes := router.Middleware(
					tenantcore.TenantOnly{},
					maintenance.Check{},
					tenantcore.ScopeSessions{},
				)
				tRoutes.Get("/status-ping", func(r *web.Request) *web.Response {
					sender := tenantconfig.String(r, "mail.sender", "default-sender")
					vat, _ := tenantconfig.Value(r, "billing.vat_rate")
					if vat == float64(0) || vat == 0 {
						return web.Text(sender + ":vat0")
					}
					return web.Text(sender)
				})
				tRoutes.Middleware(modules.Require{Key: "fleet"}).Get("/fleet", func(*web.Request) *web.Response {
					return web.Text("fleet-ok")
				})
				tRoutes.Get("/assets/{path...}", tenantcore.ServeTenantAsset("", "public", "path"))
				tRoutes.Get("/impersonate/{token}", func(r *web.Request) *web.Response {
					claim, err := impersonation.From(r).Consume(r, r.PathValue("token"))
					if err != nil {
						return web.Abort(http.StatusForbidden)
					}
					return web.Text("signed-in:" + claim.UserID + "->" + claim.RedirectURL)
				})

				// Universal route serves both central and tenant requests!
				router.Middleware(manager.UniversalIdentify(tenantcore.HeaderResolver("X-Tenant"))).
					Get("/universal", func(r *web.Request) *web.Response {
						if id, ok := tenantcore.Current(r); ok {
							return web.Text("universal:" + id)
						}
						return web.Text("universal:central")
					})
			},
		},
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

	// 1. WithRollbackOnFailure discards both the SQLite DB file and central row on error!
	err = manager.Create(ctx, "acme", "acme.test", tenantcore.WithName("Test Tenant"), tenantcore.WithRollbackOnFailure())
	if err == nil || !strings.Contains(err.Error(), "hypertable index failed") {
		t.Fatalf("expected provisioning error, got %v", err)
	}
	if _, findErr := manager.Find(ctx, "acme"); !errors.Is(findErr, tenantcore.ErrNotFound) {
		t.Fatalf("expected rolled-back tenant to be absent, got %v", findErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "acme.sqlite")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected acme.sqlite to be removed on rollback, got %v", statErr)
	}

	// Retry immediately succeeds once cause is fixed, preserving 0 VAT in Data!
	failProvision = false
	if err := manager.Create(
		ctx,
		"acme",
		"acme.test",
		tenantcore.WithName("Test Tenant"),
		tenantcore.WithData(map[string]any{"vat_rate": 0, "sender": "TEST"}),
		tenantcore.WithRollbackOnFailure(),
	); err != nil {
		t.Fatal(err)
	}
	check(t, f.get("acme.test", "/status-ping"), 200, "TEST:vat0")
	if bootstrapCleanupCount == 0 {
		t.Fatal("expected Bootstrapper cleanup to execute after request")
	}

	// 2. Module entitlement gating (disabled -> enabled -> expired).
	check(t, f.get("acme.test", "/fleet"), 403, "")
	f.mustCall("tenant-core:module:enable", "--days=7", "acme", "fleet")
	check(t, f.get("acme.test", "/fleet"), 200, "fleet-ok")

	pastStart := time.Now().UTC().Add(-48 * time.Hour)
	pastEnd := time.Now().UTC().Add(-1 * time.Hour)
	expiredMod, err := modules.From(ctx).Enable(ctx, "acme", "fleet", modules.Window(&pastStart, &pastEnd))
	if now := time.Now().UTC(); err != nil || !expiredMod.ExpiredAt(now) || expiredMod.ActiveAt(now) {
		t.Fatalf("expected expired module state, got %+v, %v", expiredMod, err)
	}
	check(t, f.get("acme.test", "/fleet"), 403, "")

	// 3. Per-tenant maintenance mode with IP allowlist & Retry-After header.
	f.mustCall("tenant-core:down", "--message=Down for maintenance", "--retry=120", "--allow=10.20.30.40", "acme")
	maintResp := f.get("acme.test", "/status-ping")
	if maintResp.Code != 503 || maintResp.Header().Get("Retry-After") != "120" {
		t.Fatalf("expected 503 with Retry-After=120, got %d %v", maintResp.Code, maintResp.Header())
	}

	allowedReq := httptest.NewRequest("GET", "http://acme.test/status-ping", nil)
	allowedReq.RemoteAddr = "10.20.30.40:54321"
	allowedW := httptest.NewRecorder()
	app.ServeHTTP(allowedW, allowedReq)
	check(t, allowedW, 200, "TEST:vat0")

	f.mustCall("tenant-core:up", "acme")
	check(t, f.get("acme.test", "/status-ping"), 200, "TEST:vat0")

	// 4. One-time UserImpersonation token (works once on matching tenant, rejected on replay).
	token, err := impersonation.From(ctx).CreateToken(ctx, "acme", "user-99", "/dashboard")
	if err != nil {
		t.Fatal(err)
	}
	check(t, f.get("acme.test", "/impersonate/"+token), 200, "signed-in:user-99->/dashboard")
	check(t, f.get("acme.test", "/impersonate/"+token), 403, "")

	// 5. Seeder, MigrateFresh, Scoped Validation, SyncResource, and Health diagnostics!
	f.mustCall("tenant-core:seed", "acme")
	err = manager.Run(ctx, "acme", func(tCtx context.Context) error {
		exists, err := tenantcore.ExistsInTenant(tCtx, "items", "sku", "SKU-1")
		if err != nil || !exists {
			t.Fatalf("ExistsInTenant = %v, %v", exists, err)
		}
		unique, err := tenantcore.UniqueInTenant(tCtx, "items", "sku", "SKU-1")
		if err != nil || unique {
			t.Fatalf("UniqueInTenant expected false, got %v, %v", unique, err)
		}
		uniqueSelf, err := tenantcore.UniqueInTenant(tCtx, "items", "sku", "SKU-1", 1)
		if err != nil || !uniqueSelf {
			t.Fatalf("UniqueInTenant with ignoreID=1 expected true, got %v, %v", uniqueSelf, err)
		}

		// Store tenant asset and verify ServeTenantAsset + traversal blocking.
		assetPath, _ := tenantcore.StoragePath(tCtx, "public", "logo.txt")
		return storage.Put(tCtx, assetPath, []byte("test-logo"))
	})
	if err != nil {
		t.Fatal(err)
	}

	check(t, f.get("acme.test", "/assets/logo.txt"), 200, "test-logo")
	check(t, f.get("acme.test", "/assets/../../secret.txt"), 404, "")

	// ResourceSyncing propagates updates and sets IsSyncingResource inside callback.
	err = resourcesync.Sync(ctx, "item", "SKU-1", nil, func(tCtx context.Context, _ tenantcore.Tenant) error {
		if !resourcesync.Syncing(tCtx) {
			t.Fatal("expected resourcesync.Syncing(tCtx) == true")
		}
		_, execErr := db.Exec(tCtx, "update items set title = ? where sku = ?", "SyncedTitle", "SKU-1")
		return execErr
	})
	if err != nil {
		t.Fatal(err)
	}

	health := manager.Health(ctx, "acme")
	if !health.Reachable || health.AppliedMigrations < 2 || health.PendingMigrations != 0 {
		t.Fatalf("unexpected Health report: %+v", health)
	}
	f.mustCall("tenant-core:health", "acme")
	f.mustCall("tenant-core:migrate-fresh", "--force", "acme")

	// Universal route works both with and without X-Tenant on central host!
	check(t, f.get("central.test", "/universal"), 200, "universal:central")
	univTenantReq := httptest.NewRequest("GET", "http://central.test/universal", nil)
	univTenantReq.Header.Set("X-Tenant", "acme")
	univW := httptest.NewRecorder()
	app.ServeHTTP(univW, univTenantReq)
	check(t, univW, 200, "universal:acme")

	// 6. Delete by exact company Name invokes BeforeDelete hook!
	f.mustCall("tenant-core:delete", "--force", "Test Tenant")
	if releasedDevicesFor != "acme" {
		t.Fatalf("expected BeforeDelete to release devices for acme, got %q", releasedDevicesFor)
	}
}
