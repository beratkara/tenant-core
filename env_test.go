package tenantcore_test

import (
	"path/filepath"
	"strings"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/internal/testapp"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// whereRoute answers /where with the current tenant, or "central".
var whereRoute = testapp.Routes(func(route *routing.Router) {
	route.Get("/where", func(r *web.Request) *web.Response {
		if id, ok := tenantcore.Current(r); ok {
			return web.Text(id)
		}
		return web.Text("central")
	})
})

func TestEnvironmentConfiguresCentralHostsAndCache(t *testing.T) {
	client := testapp.New(t, []laravel.Package{testapp.Tenancy(t)}, whereRoute, laraveltest.Env(map[string]string{
		"TENANT_CORE_CENTRAL_HOSTS": "admin.test, panel.test",
		"TENANT_CORE_CACHE_TTL":     "1m",
	}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Get("http://panel.test/where").AssertOK().AssertSee("central")
	client.Get("http://admin.test/where").AssertOK().AssertSee("central")
	client.Get("http://acme.test/where").AssertOK().AssertSee("acme")

	// With the cache on, a suspension through raw SQL (bypassing the
	// Manager's invalidation) is not seen until the entry expires.
	if _, err := db.Exec(client.Context(), "update tenant_core_tenants set status = 'suspended' where id = 'acme'"); err != nil {
		t.Fatal(err)
	}
	client.Get("http://acme.test/where").AssertOK().AssertSee("acme")
}

func TestInvalidEnvironmentStopsTheApplication(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(t.TempDir(), "catalog.sqlite")
	app, err := laravel.New(laravel.Options{
		Config: cfg, Drivers: []db.Driver{testapp.Driver{}}, Packages: []laravel.Package{testapp.Tenancy(t)},
		Env: config.NewEnv(map[string]string{"TENANT_CORE_CACHE_TTL": "soon"}),
	})
	if err == nil {
		_ = app.Close()
		t.Fatal("an invalid TENANT_CORE_CACHE_TTL was accepted")
	}
	if !strings.Contains(err.Error(), "TENANT_CORE_CACHE_TTL") {
		t.Fatalf("err = %v", err)
	}
}

func TestGlobalIdentifyCanBeRemoved(t *testing.T) {
	client := testapp.New(t, []laravel.Package{testapp.Tenancy(t)}, whereRoute,
		laraveltest.OptionFunc(func(_ testing.TB, o *laravel.Options) {
			o.Middleware = func(stack *laravel.Middleware, _ *config.Config) {
				stack.Remove(tenantcore.GlobalIdentify{})
			}
		}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Get("http://acme.test/where").AssertOK().AssertSee("central")
}
