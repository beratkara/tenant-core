package tenantconfig_test

import (
	"fmt"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/internal/testapp"
	"github.com/beratkara/tenant-core/tenantconfig"
	laravel "go.laravel.com"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestTenantDataBecomesConfiguration(t *testing.T) {
	tenancy := testapp.Tenancy(t, func(c *tenantcore.Config) {
		c.Bootstrappers = []tenantcore.Bootstrapper{tenantconfig.Bootstrapper(map[string]string{
			"sender":   "mail.sender",
			"vat_rate": "billing.vat_rate",
		})}
	})
	client := testapp.New(t, []laravel.Package{tenancy}, testapp.Routes(func(route *routing.Router) {
		route.Get("/config", func(r *web.Request) *web.Response {
			vat, ok := tenantconfig.Value(r, "billing.vat_rate")
			return web.Text(fmt.Sprintf("%s|%v|%v", tenantconfig.String(r, "mail.sender", "default"), vat, ok))
		})
	}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Command("tenant-core:create beta beta.test").AssertSuccessful()
	ctx := client.Context()
	if _, err := tenancy.UpdateData(ctx, "acme", map[string]any{"sender": "ACME", "vat_rate": 0}); err != nil {
		t.Fatal(err)
	}

	// Zero values survive; a tenant without the key falls back.
	client.Get("http://acme.test/config").AssertOK().AssertSee("ACME|0|true")
	client.Get("http://beta.test/config").AssertOK().AssertSee("default|<nil>|false")
}
