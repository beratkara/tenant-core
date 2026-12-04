// Package migrations holds the impersonation feature's central table.
package migrations

import (
	"context"

	coremigrations "github.com/beratkara/tenant-core/migrations"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// Table is the central table of one-time impersonation tokens. Only SHA-256
// hashes of the tokens are stored.
const Table = "tenant_core_impersonation_tokens"

// All lists the migrations in the order they run. Register them with
// app.Migrations(migrations.All...).
var All = []db.Migration{
	{Name: "2026_12_03_000005_tenant_core_impersonation_tokens", Run: createTokensTable},
}

func createTokensTable(ctx context.Context) error {
	return schema.Create(ctx, Table, func(t *schema.Blueprint) {
		t.String("token_hash").Length(64).Primary()
		t.String("tenant_id").Length(63).References(coremigrations.TenantsTable, "id").CascadeOnDelete()
		t.String("user_id").Length(64)
		t.String("redirect_url").Length(512).Default("/")
		t.String("auth_guard").Length(64).Default("")
		t.Timestamp("created_at").Index()
		t.Index("tenant_id")
	})
}
