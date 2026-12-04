// Package migrations holds the modules feature's central table.
package migrations

import (
	"context"

	coremigrations "github.com/beratkara/tenant-core/migrations"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// Table is the central table of module entitlements.
const Table = "tenant_core_modules"

// All lists the migrations in the order they run. Register them with
// app.Migrations(migrations.All...).
var All = []db.Migration{
	{Name: "2026_12_03_000004_tenant_core_modules", Run: createModulesTable},
}

func createModulesTable(ctx context.Context) error {
	return schema.Create(ctx, Table, func(t *schema.Blueprint) {
		t.ID()
		t.String("tenant_id").Length(63).References(coremigrations.TenantsTable, "id").CascadeOnDelete()
		t.String("module_key").Length(64)
		t.Boolean("enabled").Default(true)
		t.Timestamp("starts_at").Nullable()
		t.Timestamp("ends_at").Nullable()
		t.String("note").Length(255).Default("")
		t.Timestamps()
		t.Unique("tenant_id", "module_key")
	})
}
