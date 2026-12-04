package tenantcore_test

import (
	"context"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/internal/testapp"
	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type invoiceForm struct {
	Number string `json:"number"`
	Parent int64  `json:"parent"`
}

func (f *invoiceForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Number, rule.Required, tenantcore.Unique[Invoice]()),
		rule.Field(&f.Parent, tenantcore.Exists[Invoice]()),
	)
}

func TestValidationRulesSeeOnlyTheCurrentTenant(t *testing.T) {
	tenancy := testapp.Tenancy(t, func(c *tenantcore.Config) {
		c.Migrations = []db.Migration{{Name: "2026_12_03_000100_create_invoices", Run: func(ctx context.Context) error {
			return schema.Create(ctx, "invoices", func(t *schema.Blueprint) {
				t.ID()
				tenantcore.AddTenantColumn(t)
				t.String("number")
				t.BigInteger("amount")
			})
		}}}
	})
	client := testapp.New(t, []laravel.Package{tenancy}, testapp.API(func(route *routing.Router) {
		route.Post("/check", func(r *web.Request) *web.Response {
			if _, err := r.Validate[invoiceForm](); err != nil {
				return web.Fail(err)
			}
			return web.Text("ok")
		})
	}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Command("tenant-core:create beta beta.test").AssertSuccessful()

	var betaID int64
	err := tenancy.Run(client.Context(), "beta", func(ctx context.Context) error {
		inv := Invoice{Number: "INV-1"}
		err := tenantcore.Create(ctx, &inv)
		betaID = inv.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// beta's INV-1 does not make the number taken for acme, and beta's row
	// does not exist for acme.
	check := func(host string, body map[string]any, status int) {
		t.Helper()
		client.PostJSON("http://"+host+"/api/check", body).AssertStatus(status)
	}
	check("acme.test", map[string]any{"number": "INV-1"}, 200)
	check("beta.test", map[string]any{"number": "INV-1"}, 422)
	check("acme.test", map[string]any{"number": "INV-2", "parent": betaID}, 422)
	check("beta.test", map[string]any{"number": "INV-2", "parent": betaID}, 200)
}
