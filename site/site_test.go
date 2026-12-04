package site_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/internal/testapp"
	"github.com/beratkara/tenant-core/site"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

type fakeDNS struct {
	mu  sync.Mutex
	txt map[string][]string
	err error
}

func (f *fakeDNS) set(host string, records ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.txt == nil {
		f.txt = map[string][]string{}
	}
	f.txt[host] = records
}

func (f *fakeDNS) LookupTXT(_ context.Context, host string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.txt[host], f.err
}

func newApp(t *testing.T, dns *fakeDNS) (*laraveltest.Client, *tenantcore.Manager) {
	t.Helper()
	tenancy := testapp.Tenancy(t, func(c *tenantcore.Config) { c.CentralHosts = []string{"app.example.com"} })
	sites := site.New(func(c *site.Config) {
		c.Zone = "Example.com"
		c.VerifyPrefix = "_platform"
		c.VerifyTokenPrefix = "platform-verify="
		c.ReservedSubdomains = []string{"panel"}
		c.DNSLookup = dns
	})
	client := testapp.New(t, []laravel.Package{tenancy, sites}, testapp.Routes(func(route *routing.Router) {
		public := route.Middleware(tenancy.IdentifyByDomain(), tenantcore.TenantOnly{}, site.Published{})
		public.Get("/products", func(r *web.Request) *web.Response {
			d, _ := tenantcore.CurrentDomain(r)
			tenant, _ := tenantcore.CurrentTenant(r)
			return web.Text(tenant.Name + "@" + d.Host)
		})
	}))
	return client, tenancy
}

func TestSubdomainsCustomDomainsVerificationAndCanonicalRedirects(t *testing.T) {
	dns := &fakeDNS{}
	client, tenancy := newApp(t, dns)
	ctx := client.Context()
	sites := site.From(ctx)

	company, err := tenancy.CreateAuto(ctx, "", tenantcore.WithName("Test Tenant"), site.WithSubdomain())
	if err != nil {
		t.Fatal(err)
	}
	auto, err := sites.EnsureSubdomain(ctx, company.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(auto.Host, ".example.com") || auto.IsCustom || !auto.IsVerified() || !auto.IsPrimary {
		t.Fatalf("subdomain = %+v", auto)
	}
	if again, _ := sites.EnsureSubdomain(ctx, company.ID); again.Host != auto.Host {
		t.Fatalf("EnsureSubdomain is not idempotent: %s then %s", auto.Host, again.Host)
	}

	if _, err := sites.AddCustomDomain(ctx, company.ID, "other.example.com"); !errors.Is(err, site.ErrPlatformDomain) {
		t.Fatalf("claiming the zone = %v", err)
	}
	if _, err := sites.AddCustomDomain(ctx, company.ID, "app.example.com"); !errors.Is(err, site.ErrPlatformDomain) {
		t.Fatalf("claiming a central host = %v", err)
	}
	if _, err := sites.AddCustomDomain(ctx, company.ID, "panel.com"); !errors.Is(err, site.ErrReservedSubdomain) {
		t.Fatalf("claiming a reserved label = %v", err)
	}

	custom, err := sites.AddCustomDomain(ctx, company.ID, "https://TEST-TENANT.COM/about?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if custom.Host != "test-tenant.com" || !custom.IsCustom || custom.IsVerified() {
		t.Fatalf("custom = %+v", custom)
	}
	client.Get("http://test-tenant.com/products").AssertNotFound()
	client.Get("http://" + auto.Host + "/products").AssertOK().AssertSee("Test Tenant@" + auto.Host)

	d, ok, err := sites.VerifyDomain(ctx, custom.Host)
	if err != nil || ok || !strings.Contains(d.VerificationError, "bulunamadı") {
		t.Fatalf("missing record: %v %+v %v", ok, d, err)
	}
	dns.set("_platform.test-tenant.com", "platform-verify=wrong")
	d, ok, err = sites.VerifyDomain(ctx, custom.Host)
	if err != nil || ok || !strings.Contains(d.VerificationError, "eşleşmiyor") {
		t.Fatalf("wrong record: %v %+v %v", ok, d, err)
	}
	host, value := sites.VerificationRecord(custom)
	dns.set(host, "other=1", value)
	if d, ok, err = sites.VerifyDomain(ctx, custom.Host); err != nil || !ok || d.VerificationError != "" {
		t.Fatalf("valid record: %v %+v %v", ok, d, err)
	}

	client.WithoutRedirects().Get("http://test-tenant.com/products?city=test").
		AssertStatus(301).AssertHeader("Location", "https://"+auto.Host+"/products?city=test")

	if _, err := tenancy.MakePrimaryDomain(ctx, custom.Host); err != nil {
		t.Fatal(err)
	}
	client.Get("http://test-tenant.com/products").AssertOK()
	client.WithoutRedirects().Get("http://"+auto.Host+"/products?gun=3").
		AssertStatus(301).AssertHeader("Location", "https://test-tenant.com/products?gun=3")

	if err := sites.RemoveCustomDomain(ctx, auto.Host); !errors.Is(err, site.ErrPlatformDomain) {
		t.Fatalf("removing the platform subdomain = %v", err)
	}
	if err := sites.RemoveCustomDomain(ctx, custom.Host); err != nil {
		t.Fatal(err)
	}
	client.Get("http://" + auto.Host + "/products").AssertOK().AssertSee("Test Tenant@" + auto.Host)
}

func TestRegenerateSubdomainKeepsThePrimary(t *testing.T) {
	client, tenancy := newApp(t, &fakeDNS{})
	ctx := client.Context()
	if err := tenancy.Create(ctx, "acme", "", site.WithSubdomain()); err != nil {
		t.Fatal(err)
	}
	old, err := site.From(ctx).EnsureSubdomain(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := site.From(ctx).RegenerateSubdomain(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Host == old.Host || !fresh.IsPrimary {
		t.Fatalf("regenerated %+v from %+v", fresh, old)
	}
	if _, err := tenancy.FindDomain(ctx, old.Host); !errors.Is(err, tenantcore.ErrDomainNotFound) {
		t.Fatalf("old subdomain still exists: %v", err)
	}
}

func TestVerifyKeepsTheDomainWhenTheResolverFails(t *testing.T) {
	dns := &fakeDNS{err: errors.New("resolver unreachable")}
	client, tenancy := newApp(t, dns)
	ctx := client.Context()
	client.Command("tenant-core:create acme").AssertSuccessful()
	client.Command("tenant-core:domain:custom acme acme.com").AssertSuccessful().AssertErrorOutputContains("_platform.acme.com")

	if _, ok, err := site.From(ctx).VerifyDomain(ctx, "acme.com"); err == nil || ok {
		t.Fatalf("VerifyDomain with a failing resolver = %v, %v", ok, err)
	}
	client.Command("tenant-core:domain:verify acme.com").AssertFailed()
	d, err := tenancy.FindDomain(ctx, "acme.com")
	if err != nil {
		t.Fatal(err)
	}
	if d.VerificationError != "" || d.IsVerified() {
		t.Fatalf("the resolver failure was recorded: %+v", d)
	}
}

func TestPublishedRefusesAnotherTenantsHost(t *testing.T) {
	tenancy := testapp.Tenancy(t, func(c *tenantcore.Config) { c.DisableGlobalIdentify = true })
	client := testapp.New(t, []laravel.Package{tenancy, site.New()}, testapp.Routes(func(route *routing.Router) {
		route.Middleware(tenancy.IdentifyByHeader("X-Tenant"), site.Published{}).
			Get("/site", func(r *web.Request) *web.Response { return web.Text(tenantcore.MustCurrent(r)) })
	}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Command("tenant-core:create beta beta.test").AssertSuccessful()

	client.WithHeader("X-Tenant", "acme").Get("http://acme.test/site").AssertOK().AssertSee("acme")
	client.WithHeader("X-Tenant", "beta").Get("http://acme.test/site").AssertNotFound()
}

func TestEnsureSubdomainsCommand(t *testing.T) {
	client, tenancy := newApp(t, &fakeDNS{})
	client.Command("tenant-core:create acme").AssertSuccessful()
	client.Command("tenant-core:create beta").AssertSuccessful()
	client.Command("tenant-core:domain:ensure-subdomains").AssertSuccessful().AssertErrorOutputContains("2 tenants")
	for _, id := range []string{"acme", "beta"} {
		d, err := tenancy.PrimaryDomain(client.Context(), id)
		if err != nil || !strings.HasSuffix(d.Host, ".example.com") {
			t.Fatalf("%s primary = %+v, %v", id, d, err)
		}
	}
}

func TestEnvironmentConfiguresTheZone(t *testing.T) {
	tenancy := testapp.Tenancy(t)
	client := testapp.New(t, []laravel.Package{tenancy, site.New()},
		laraveltest.Env(map[string]string{"TENANT_CORE_SITE_ZONE": "sites.test", "TENANT_CORE_SITE_RESERVED": "blog"}))
	ctx := client.Context()
	if got := site.From(ctx).Config(); got.Zone != "sites.test" || len(got.ReservedSubdomains) != 1 {
		t.Fatalf("Config = %+v", got)
	}
	client.Command("tenant-core:create acme").AssertSuccessful()
	if _, err := site.From(ctx).AddCustomDomain(ctx, "acme", "blog.com"); !errors.Is(err, site.ErrReservedSubdomain) {
		t.Fatalf("reserved label from the environment = %v", err)
	}
}
