// Package migrations holds tenant-core's central catalogue migrations: the
// tenants and domains tables every installation needs. Optional features ship
// their own migrations in their own packages and register them only when the
// feature is installed.
//
// The names keep the timestamped form Laravel orders migrations by, and must
// never change once released: the migrator records them in the migrations
// table.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// Table names of the central catalogue.
const (
	TenantsTable = "tenant_core_tenants"
	DomainsTable = "tenant_core_domains"
)

// All lists the migrations in the order they run. Register them with
// app.Migrations(migrations.All...).
var All = []db.Migration{
	{Name: "2026_12_03_000001_tenant_core_tenants", Run: createTenantsTable},
	{Name: "2026_12_03_000002_tenant_core_domains", Run: createDomainsTable},
}

func createTenantsTable(ctx context.Context) error {
	return schema.Create(ctx, TenantsTable, func(t *schema.Blueprint) {
		t.String("id").Length(63).Primary()
		t.String("name").Length(255).Default("")
		t.String("email").Length(255).Default("")
		t.String("phone").Length(64).Default("")
		t.String("owner_id").Length(64).Default("").Index()
		t.String("status").Length(32).Default("pending").Index()
		t.Boolean("ready").Default(false)
		t.Text("data").Nullable()
		t.Timestamps()
	})
}

func createDomainsTable(ctx context.Context) error {
	return schema.Create(ctx, DomainsTable, func(t *schema.Blueprint) {
		t.String("host").Length(253).Primary()
		t.String("tenant_id").Length(63).References(TenantsTable, "id").CascadeOnDelete()
		t.Boolean("is_primary").Default(false)
		t.Boolean("is_custom").Default(false)
		t.String("verification_token").Length(64).Nullable()
		t.Timestamp("verified_at").Nullable()
		t.String("verification_error").Length(255).Nullable()
		t.Timestamp("verification_checked_at").Nullable()
		t.Timestamp("created_at").Nullable()
		t.Index("tenant_id")
	})
}
