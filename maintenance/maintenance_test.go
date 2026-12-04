package maintenance_test

import (
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/internal/testapp"
	"github.com/beratkara/tenant-core/maintenance"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func newApp(t *testing.T) *laraveltest.Client {
	t.Helper()
	tenancy := testapp.Tenancy(t)
	client := testapp.New(t, []laravel.Package{tenancy, maintenance.New()}, testapp.Routes(func(route *routing.Router) {
		site := route.Middleware(maintenance.Check{})
		site.Get("/", func(*web.Request) *web.Response { return web.Text("home") })
		site.Get("/health", func(*web.Request) *web.Response { return web.Text("ok") })
	}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Command("tenant-core:create beta beta.test").AssertSuccessful()
	return client
}

func TestDownAndUp(t *testing.T) {
	client := newApp(t)

	client.Command("tenant-core:down --message=Bakimda --retry=120 acme").AssertSuccessful()
	client.Get("http://acme.test/").AssertServiceUnavailable().AssertHeader("Retry-After", "120")
	client.Get("http://beta.test/").AssertOK().AssertSee("home")

	tenant, err := tenantcore.From(client.Context()).Find(client.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if s, down := maintenance.Of(tenant); !down || s.Message != "Bakimda" || s.RetryAfterSeconds != 120 {
		t.Fatalf("Of = %+v, %v", s, down)
	}

	client.Command("tenant-core:up acme").AssertSuccessful()
	client.Get("http://acme.test/").AssertOK().AssertSee("home")
}

func TestAllowedIPsAndExemptPathsPassThrough(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	if _, err := maintenance.Down(ctx, "acme", maintenance.Settings{
		AllowedIPs:  []string{"10.0.0.0/8"},
		ExceptPaths: []string{"health"},
	}); err != nil {
		t.Fatal(err)
	}
	client.Get("http://acme.test/").AssertServiceUnavailable()
	client.WithIP("10.1.2.3").Get("http://acme.test/").AssertOK()
	client.Get("http://acme.test/health").AssertOK()
}

func TestCheckOutsideATenantIsNotFound(t *testing.T) {
	newApp(t).Get("http://central.test/").AssertNotFound()
}
