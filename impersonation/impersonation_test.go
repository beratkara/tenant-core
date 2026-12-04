package impersonation_test

import (
	"context"
	"errors"
	"testing"
	"time"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/impersonation"
	"github.com/beratkara/tenant-core/internal/testapp"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func newApp(t *testing.T, edit ...func(*tenantcore.Config)) (*laraveltest.Client, *tenantcore.Manager) {
	t.Helper()
	tenancy := testapp.Tenancy(t, edit...)
	client := testapp.New(t, []laravel.Package{tenancy, impersonation.New()}, testapp.Routes(func(route *routing.Router) {
		route.Get("/impersonate/{token}", func(r *web.Request) *web.Response {
			claim, err := impersonation.From(r).Consume(r, r.PathValue("token"))
			if err != nil {
				return web.Fail(err)
			}
			return web.Text(claim.UserID + "->" + claim.RedirectURL)
		})
	}))
	client.Command("tenant-core:create acme acme.test").AssertSuccessful()
	client.Command("tenant-core:create beta beta.test").AssertSuccessful()
	return client, tenancy
}

func TestATokenWorksOnceInItsOwnTenant(t *testing.T) {
	client, _ := newApp(t)
	ctx := client.Context()
	token, err := impersonation.From(ctx).CreateToken(ctx, "acme", "user-9", "/dashboard")
	if err != nil {
		t.Fatal(err)
	}
	client.Get("http://acme.test/impersonate/" + token).AssertOK().AssertSee("user-9->/dashboard")
	client.Get("http://acme.test/impersonate/" + token).AssertForbidden()
}

func TestATokenDiesOnItsFirstFailedProbe(t *testing.T) {
	client, _ := newApp(t)
	ctx := client.Context()
	token, err := impersonation.From(ctx).CreateToken(ctx, "acme", "u1", "/")
	if err != nil {
		t.Fatal(err)
	}
	client.Get("http://beta.test/impersonate/" + token).AssertForbidden()
	client.Get("http://acme.test/impersonate/" + token).AssertForbidden()
}

func TestATokenExpires(t *testing.T) {
	client, _ := newApp(t)
	ctx := client.Context()
	token, err := impersonation.From(ctx).CreateToken(ctx, "acme", "u1", "/")
	if err != nil {
		t.Fatal(err)
	}
	client.Travel(impersonation.DefaultTTL + time.Second)
	client.Get("http://acme.test/impersonate/" + token).AssertForbidden()
}

func TestTheTTLComesFromTheEnvironment(t *testing.T) {
	tenancy := testapp.Tenancy(t)
	client := testapp.New(t, []laravel.Package{tenancy, impersonation.New()},
		laraveltest.Env(map[string]string{"TENANT_CORE_IMPERSONATION_TTL": "10m"}))
	client.Command("tenant-core:create acme").AssertSuccessful()
	ctx := client.Context()
	token, err := impersonation.From(ctx).CreateToken(ctx, "acme", "u1", "/")
	if err != nil {
		t.Fatal(err)
	}
	client.Travel(5 * time.Minute)
	err = tenancy.Run(client.Context(), "acme", func(ctx context.Context) error {
		_, err := impersonation.From(ctx).Consume(ctx, token)
		return err
	})
	if err != nil {
		t.Fatalf("token with a 10m TTL died after 5m: %v", err)
	}
}

func TestConsumeRefusesToRunInsideACentralTransaction(t *testing.T) {
	client, tenancy := newApp(t)
	ctx := client.Context()
	token, err := impersonation.From(ctx).CreateToken(ctx, "acme", "u1", "/")
	if err != nil {
		t.Fatal(err)
	}
	// In SharedSchema the tenant transaction is on the central connection,
	// so the delete would roll back with the caller.
	err = tenancy.RunInTransaction(ctx, "acme", func(ctx context.Context) error {
		_, err := impersonation.From(ctx).Consume(ctx, token)
		return err
	})
	if !errors.Is(err, impersonation.ErrInTransaction) {
		t.Fatalf("Consume in a transaction = %v, want ErrInTransaction", err)
	}
	client.Get("http://acme.test/impersonate/" + token).AssertOK()
}

func TestPruneDeletesExpiredTokens(t *testing.T) {
	client, _ := newApp(t)
	ctx := client.Context()
	if _, err := impersonation.From(ctx).CreateToken(ctx, "acme", "u1", "/"); err != nil {
		t.Fatal(err)
	}
	client.AssertDatabaseCount("tenant_core_impersonation_tokens", 1)
	client.Travel(time.Hour)
	if err := impersonation.From(client.Context()).Prune(client.Context()); err != nil {
		t.Fatal(err)
	}
	client.AssertDatabaseCount("tenant_core_impersonation_tokens", 0)
}
