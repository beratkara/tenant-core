package tenantcore_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beratkara/tenant-core/internal/testapp"

	tenantcore "github.com/beratkara/tenant-core"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/log"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestLifecycleMetadataCacheEventsAndCLI(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "catalog.sqlite")

	var mu sync.Mutex
	var eventsLog []string
	record := func(entry string) {
		mu.Lock()
		eventsLog = append(eventsLog, entry)
		mu.Unlock()
	}

	manager := tenantcore.New(tenantcore.Config{
		CentralHosts: []string{"central.test"},
		Drivers:      []db.Driver{testapp.Driver{}},
		CacheTTL:     5 * time.Minute,
		Isolation: tenantcore.SeparateDatabase{
			Database:     tenantcore.SQLiteFilePerTenant(dir),
			DropOnDelete: true,
			MaxPools:     4,
		},
	})

	app, err := laravel.New(laravel.Options{
		Config:   cfg,
		Drivers:  []db.Driver{testapp.Driver{}},
		Packages: []laravel.Package{manager},
		Listeners: []laravel.Listener{
			laravel.Listen(func(_ context.Context, e tenantcore.TenantCreated) error {
				record("created:" + e.Tenant.ID)
				return nil
			}),
			laravel.Listen(func(_ context.Context, e tenantcore.TenantUpdated) error {
				record("updated:" + e.Tenant.ID)
				return nil
			}),
			laravel.Listen(func(_ context.Context, e tenantcore.TenantSuspended) error {
				record("suspended:" + e.TenantID)
				return nil
			}),
			laravel.Listen(func(_ context.Context, e tenantcore.TenantActivated) error {
				record("activated:" + e.TenantID)
				return nil
			}),
			laravel.Listen(func(_ context.Context, e tenantcore.DomainAdded) error {
				record("domain_added:" + e.Domain.Host)
				return nil
			}),
			laravel.Listen(func(_ context.Context, e tenantcore.DomainRemoved) error {
				record("domain_removed:" + e.Host)
				return nil
			}),
			laravel.Listen(func(_ context.Context, e tenantcore.TenantDeleted) error {
				record("deleted:" + e.TenantID)
				return nil
			}),
		},
		Routes: laravel.Routes{
			Web: func(router *routing.Router, _ *config.Config) {
				router.Middleware(tenantcore.TenantOnly{}).Get("/whoami", func(r *web.Request) *web.Response {
					tenant, _ := tenantcore.CurrentTenant(r)
					return web.Text(tenant.ID + "|" + tenant.Name + "|" + tenant.MetaString("plan"))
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

	f := &fixture{t: t, app: app, manager: manager, ctx: app.Context(t.Context())}
	f.mustCall("migrate", "--force")

	// Create via CLI with flags.
	f.mustCall("tenant-core:create", "--name=Acme Corp", "--primary", "acme", "acme.test")
	if _, err := manager.UpdateData(f.ctx, "acme", map[string]any{"plan": "enterprise", "seats": 50}); err != nil {
		t.Fatal(err)
	}

	// Served from cache on subsequent requests, reflecting updated metadata.
	check(t, f.get("acme.test", "/whoami"), 200, "acme|Acme Corp|enterprise")
	check(t, f.get("acme.test", "/whoami"), 200, "acme|Acme Corp|enterprise")

	// Add and remove secondary domain via CLI.
	f.mustCall("tenant-core:domain:add", "--primary", "acme", "portal.acme.test")
	check(t, f.get("portal.acme.test", "/whoami"), 200, "acme|Acme Corp|enterprise")

	domains, err := manager.Domains(f.ctx, "acme")
	if err != nil || len(domains) != 2 || domains[0].Host != "portal.acme.test" || !domains[0].IsPrimary {
		t.Fatalf("unexpected domains order/primary: %+v, %v", domains, err)
	}

	listOut := f.mustCall("tenant-core:list")
	if !strings.Contains(listOut, "acme (Acme Corp): active") || !strings.Contains(listOut, "portal.acme.test*") {
		t.Fatalf("unexpected list output: %s", listOut)
	}

	// Suspend blocks HTTP with 403 Forbidden and Run with ErrSuspended immediately (invalidating TTL cache).
	f.mustCall("tenant-core:suspend", "acme")
	check(t, f.get("acme.test", "/whoami"), 403, "")
	if err := manager.Run(f.ctx, "acme", func(context.Context) error { return nil }); !errors.Is(err, tenantcore.ErrSuspended) {
		t.Fatalf("Run on suspended tenant = %v, want ErrSuspended", err)
	}
	if statusOut := f.mustCall("tenant-core:status", "acme"); !strings.Contains(statusOut, "acme: suspended") {
		t.Fatalf("unexpected status output: %s", statusOut)
	}

	// Reactivate restores 200 OK immediately.
	f.mustCall("tenant-core:activate", "acme")
	check(t, f.get("acme.test", "/whoami"), 200, "acme|Acme Corp|enterprise")

	// Remove secondary domain -> 404 on removed domain, 200 on remaining domain.
	f.mustCall("tenant-core:domain:remove", "portal.acme.test")
	check(t, f.get("portal.acme.test", "/whoami"), 404, "")
	check(t, f.get("acme.test", "/whoami"), 200, "acme|Acme Corp|enterprise")

	// Delete tenant via CLI.
	f.mustCall("tenant-core:delete", "--force", "acme")
	check(t, f.get("acme.test", "/whoami"), 404, "")

	mu.Lock()
	joinedEvents := strings.Join(eventsLog, ",")
	mu.Unlock()
	for _, expected := range []string{
		"created:acme",
		"updated:acme",
		"domain_added:portal.acme.test",
		"suspended:acme",
		"activated:acme",
		"domain_removed:portal.acme.test",
		"deleted:acme",
	} {
		if !strings.Contains(joinedEvents, expected) {
			t.Errorf("missing expected lifecycle event %q in %q", expected, joinedEvents)
		}
	}
}

func TestComposableHTTPResolvers(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "catalog.sqlite")

	manager := tenantcore.New(tenantcore.Config{
		CentralHosts: []string{"central.saas.test"},
		Drivers:      []db.Driver{testapp.Driver{}},
		Isolation:    tenantcore.SharedSchema{},
		Resolve: tenantcore.ChainResolvers(
			tenantcore.HeaderResolver("X-Tenant-ID"),
			tenantcore.SubdomainResolver("saas.test"),
			tenantcore.PathPrefixResolver(1), // /t/<tenant>/...
			tenantcore.QueryParamResolver("tenant"),
			tenantcore.CookieResolver("tenant_id"),
		),
	})

	app, err := laravel.New(laravel.Options{
		Config:   cfg,
		Drivers:  []db.Driver{testapp.Driver{}},
		Packages: []laravel.Package{manager},
		Routes: laravel.Routes{
			Web: func(router *routing.Router, _ *config.Config) {
				router.Get("/ping", func(r *web.Request) *web.Response {
					if id, ok := tenantcore.Current(r); ok {
						return web.Text("tenant:" + id)
					}
					return web.Text("central")
				})
				router.Get("/t/{slug}/ping", func(r *web.Request) *web.Response {
					return web.Text("tenant:" + tenantcore.MustCurrent(r))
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

	f := &fixture{t: t, app: app, manager: manager, ctx: app.Context(t.Context())}
	f.mustCall("migrate", "--force")
	// Domainless tenant creation works cleanly for header/subdomain/path resolvers.
	f.mustCall("tenant-core:create", "acme")
	f.mustCall("tenant-core:create", "beta")

	send := func(rawURL string, mutate func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", rawURL, nil)
		if mutate != nil {
			mutate(req)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}

	// 1. Central host bypasses tenant resolution.
	check(t, send("http://central.saas.test/ping", nil), 200, "central")

	// 2. SubdomainResolver matches <id>.saas.test.
	check(t, send("http://acme.saas.test/ping", nil), 200, "tenant:acme")
	check(t, send("http://nested.acme.saas.test/ping", nil), 404, "")

	// 3. HeaderResolver takes precedence in ChainResolvers.
	check(t, send("http://acme.saas.test/ping", func(r *http.Request) {
		r.Header.Set("X-Tenant-ID", "beta")
	}), 200, "tenant:beta")

	// 4. PathPrefixResolver resolves /t/acme/ping on an arbitrary API host.
	check(t, send("http://api.internal/t/acme/ping", nil), 200, "tenant:acme")

	// 5. QueryParamResolver resolves ?tenant=beta.
	check(t, send("http://api.internal/ping?tenant=beta", nil), 200, "tenant:beta")

	// 6. CookieResolver resolves cookie tenant_id=acme.
	check(t, send("http://api.internal/ping", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "tenant_id", Value: "acme"})
	}), 200, "tenant:acme")
}

func TestPoolEvictionWhileInFlightAndObservabilityHelpers(t *testing.T) {
	f := start(t, func(c *tenantcore.Config) {
		c.MaxPools = 4
	})
	f.mustCall("tenant-core:create", "acme", "acme.test")

	entered := make(chan struct{})
	releaseInFlight := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
			close(entered)
			<-releaseInFlight
			// In-flight query after EvictPool must still succeed on its held connection!
			val, err := db.SelectOne[string](ctx, "select body from notes where id = 1")
			if err != nil {
				return err
			}
			if val != "acme" {
				return errors.New("unexpected note value: " + val)
			}
			return nil
		})
	}()

	<-entered
	statsBefore := f.manager.PoolStats()
	if statsBefore.Open != 1 || statsBefore.Active != 1 {
		t.Fatalf("PoolStats while active = %+v", statsBefore)
	}

	// Evict acme while the goroutine above still holds the pool.
	if err := f.manager.EvictPool("acme"); err != nil {
		t.Fatal(err)
	}

	// A concurrent request for acme immediately opens a fresh pool without waiting.
	check(t, f.get("acme.test", "/note"), 200, "acme")

	close(releaseInFlight)
	if err := <-done; err != nil {
		t.Fatalf("in-flight work after EvictPool failed: %v", err)
	}

	// Verify CacheKey, StoragePath, and Laravel log context enrichment.
	err := f.manager.Run(f.ctx, "acme", func(ctx context.Context) error {
		key, err := tenantcore.CacheKey(ctx, "dashboard")
		if err != nil || key != "tenant:acme:dashboard" {
			t.Fatalf("CacheKey = %q, %v", key, err)
		}

		p, err := tenantcore.StoragePath(ctx, "invoices", "../invoices/2026.pdf")
		if err != nil || p != "tenants/acme/invoices/2026.pdf" {
			t.Fatalf("StoragePath = %q, %v", p, err)
		}

		logVal, ok := log.Value(ctx, "tenant_id")
		if !ok || logVal.String() != "acme" {
			t.Fatalf("log.Value(tenant_id) = %v, %v; want acme", logVal, ok)
		}

		if _, ok := log.Value(tenantcore.Central(ctx), "tenant_id"); ok {
			t.Fatal("expected Central(ctx) to clear tenant_id log attribute")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
