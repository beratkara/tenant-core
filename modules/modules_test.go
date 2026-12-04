package modules_test

import (
	"errors"
	"testing"
	"time"

	"github.com/beratkara/tenant-core/internal/testapp"
	"github.com/beratkara/tenant-core/modules"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func newApp(t *testing.T, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()
	tenancy := testapp.Tenancy(t)
	routes := testapp.Routes(func(route *routing.Router) {
		route.Middleware(modules.Require{Key: "fleet"}).Get("/fleet", func(*web.Request) *web.Response {
			return web.Text("fleet")
		})
	})
	client := testapp.New(t, []laravel.Package{tenancy, modules.New()}, append([]laraveltest.Option{routes}, with...)...)
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	return client
}

func TestRequireFollowsTheEntitlement(t *testing.T) {
	client := newApp(t)

	client.Get("http://acme.test/fleet").AssertForbidden()
	client.Command("tenant-core:module:enable --days=7 acme fleet").AssertSuccessful()
	client.Get("http://acme.test/fleet").AssertOK().AssertSee("fleet")
	client.Command("tenant-core:module:list acme").AssertSuccessful().AssertOutputContains("fleet: active")

	client.Command("tenant-core:module:disable acme fleet").AssertSuccessful()
	client.Get("http://acme.test/fleet").AssertForbidden()
	client.Command("tenant-core:module:list acme").AssertOutputContains("fleet: disabled")
}

func TestAModuleExpiresAtTheEndOfItsWindow(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	start := client.Now()
	end := start.Add(24 * time.Hour)
	m, err := modules.From(ctx).Enable(ctx, "acme", "Fleet", modules.Window(&start, &end), modules.Note("trial"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Key != "fleet" || m.Note != "trial" || !m.ActiveAt(start) {
		t.Fatalf("Enable = %+v", m)
	}
	if days := m.DaysLeftAt(start); days == nil || *days != 1 {
		t.Fatalf("DaysLeftAt = %v, want 1", days)
	}
	client.Get("http://acme.test/fleet").AssertOK()

	client.Travel(25 * time.Hour)
	client.Get("http://acme.test/fleet").AssertForbidden()
	client.Command("tenant-core:module:list acme").AssertOutputContains("fleet: expired")
}

func TestRequireFailsClosedOutsideATenant(t *testing.T) {
	client := newApp(t)
	client.Command("tenant-core:module:enable acme fleet").AssertSuccessful()
	client.Get("http://central.test/fleet").AssertForbidden()
}

func TestEnableNeedsAnExistingTenant(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	if _, err := modules.From(ctx).Enable(ctx, "ghost", "fleet"); err == nil {
		t.Fatal("enabled a module for a tenant that does not exist")
	}
	if active, err := modules.From(ctx).Active(ctx, "acme", "fleet"); err != nil || active {
		t.Fatalf("Active without a row = %v, %v", active, err)
	}
	if _, err := modules.From(ctx).Get(ctx, "acme", "fleet"); !errors.Is(err, modules.ErrDisabled) {
		t.Fatalf("Get without a row = %v, want ErrDisabled", err)
	}
}
