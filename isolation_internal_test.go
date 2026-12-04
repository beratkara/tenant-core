package tenantcore

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/beratkara/tenant-core/adapter"
	"go.laravel.com/db"
)

type customTestAdapter struct {
	adapter.Adapter
	tag string
}

func (a customTestAdapter) ConfigureSchema(baseCfg db.Config, schemaName string, _ []string) (db.Config, error) {
	out := baseCfg
	out.Init = append(slices.Clone(baseCfg.Init), "USE CUSTOM "+a.tag+" "+schemaName)
	return out, nil
}

func lookup(t *testing.T, scheme string) adapter.Adapter {
	t.Helper()
	a, ok := adapter.Lookup(scheme)
	if !ok {
		t.Fatalf("no adapter for %q", scheme)
	}
	return a
}

func TestMultiDatabaseAdaptersAcrossAllBuiltInAndCustomEngines(t *testing.T) {
	mgr := New(Config{
		Isolation: SeparateSchema{
			SearchPathFallback: []string{"public"},
		},
	})

	schemaStrat, ok := mgr.iso.(*schemaIsolator)
	if !ok {
		t.Fatalf("expected *schemaIsolator, got %T", mgr.iso)
	}

	name, err := schemaStrat.schemaNameFor("acme-eu")
	if err != nil || name != "tenant_acme_eu" {
		t.Fatalf("schemaNameFor = %q, %v; want tenant_acme_eu", name, err)
	}

	// 1. PostgreSQL & CockroachDB / TimescaleDB
	for _, scheme := range []string{"postgres", "cockroachdb", "timescaledb"} {
		cfg, gotScheme, err := schemaStrat.buildTenantDBConfig(db.Config{
			URL:  scheme + "://app:secret@127.0.0.1:5432/saas",
			Init: []string{"SET statement_timeout = 5000"},
		}, name)
		if err != nil || gotScheme != scheme {
			t.Fatalf("%s buildTenantDBConfig: %v (scheme=%q)", scheme, err, gotScheme)
		}
		if len(cfg.Init) != 2 || cfg.Init[1] != `SET search_path TO "tenant_acme_eu", "public"` {
			t.Fatalf("unexpected %s Init: %#v", scheme, cfg.Init)
		}
	}

	// 2. MySQL, MariaDB & TiDB
	for _, scheme := range []string{"mysql", "mariadb", "tidb"} {
		cfg, gotScheme, err := schemaStrat.buildTenantDBConfig(db.Config{
			URL:      scheme + "://root:secret@127.0.0.1:3306/central?charset=utf8mb4",
			WriteURL: scheme + "://root:secret@primary:3306/central",
		}, name)
		if err != nil || gotScheme != scheme {
			t.Fatalf("%s buildTenantDBConfig: %v", scheme, err)
		}
		if !strings.Contains(cfg.URL, "/tenant_acme_eu?") || !strings.HasSuffix(cfg.WriteURL, "/tenant_acme_eu") {
			t.Fatalf("unexpected %s URLs: URL=%q WriteURL=%q", scheme, cfg.URL, cfg.WriteURL)
		}
		if len(cfg.Init) != 1 || cfg.Init[0] != "USE `tenant_acme_eu`" {
			t.Fatalf("unexpected %s Init: %#v", scheme, cfg.Init)
		}
	}

	// 3. SQLite & DuckDB file-based engines
	sqliteCfg, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "sqlite:/var/data/catalog.sqlite"}, name)
	if err != nil || sqliteCfg.URL != "sqlite:/var/data/catalog.tenant_acme_eu.sqlite" {
		t.Fatalf("unexpected sqlite schema config: %+v, %v", sqliteCfg, err)
	}
	duckCfg, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "duckdb:/var/data/analytics"}, name)
	if err != nil || duckCfg.URL != "duckdb:/var/data/analytics.tenant_acme_eu.duckdb" {
		t.Fatalf("unexpected duckdb schema config: %+v, %v", duckCfg, err)
	}
	if _, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "sqlite::memory:"}, name); err == nil {
		t.Fatal("expected :memory: SeparateSchema to return an error")
	}

	// 4. SQL Server (MSSQL)
	// SQL Server cannot switch the default schema of a pooled connection, so
	// SeparateSchema must refuse rather than send every tenant to dbo.
	if _, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "sqlserver://sa:pass@127.0.0.1:1433?database=saas"}, name); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("sqlserver SeparateSchema err = %v, want ErrUnsupported", err)
	}

	// 5. ClickHouse
	chCfg, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "clickhouse://default@127.0.0.1:9000/analytics"}, name)
	if err != nil || !strings.HasSuffix(chCfg.URL, "/tenant_acme_eu") || chCfg.Init[0] != "USE `tenant_acme_eu`" {
		t.Fatalf("unexpected clickhouse schema config: %+v, %v", chCfg, err)
	}

	// 6. Oracle
	oraCfg, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "oracle://system:pass@127.0.0.1:1521/FREEPDB1"}, name)
	if err != nil || oraCfg.Init[0] != `ALTER SESSION SET CURRENT_SCHEMA = "TENANT_ACME_EU"` {
		t.Fatalf("unexpected oracle schema config: %+v, %v", oraCfg, err)
	}

	// 7. Custom Registered DatabaseAdapter (e.g. Spanner / Snowflake / Custom Proxy)
	RegisterDatabaseAdapter(customTestAdapter{Adapter: lookup(t, "sqlite"), tag: "SPANNER"}, "spanner")
	customCfg, _, err := schemaStrat.buildTenantDBConfig(db.Config{URL: "spanner://project/instance/db"}, name)
	if err != nil || len(customCfg.Init) != 1 || customCfg.Init[0] != "USE CUSTOM SPANNER tenant_acme_eu" {
		t.Fatalf("unexpected custom spanner adapter config: %+v, %v", customCfg, err)
	}

	// 8. Session-level RLS config across PostgreSQL, SQL Server, MySQL, and Oracle
	pgRLS, err := lookup(t, "postgres").ConfigureSessionTenant(db.Config{URL: "postgres://localhost/app"}, "app.current_tenant", "acme")
	if err != nil || pgRLS.Init[0] != "SET app.current_tenant = 'acme'" {
		t.Fatalf("pgRLS = %+v, %v", pgRLS, err)
	}
	msRLS, err := lookup(t, "sqlserver").ConfigureSessionTenant(db.Config{URL: "sqlserver://localhost?database=app"}, "tenant_id", "acme")
	if err != nil || !strings.Contains(msRLS.Init[0], "@key=N'tenant_id', @value=N'acme'") {
		t.Fatalf("msRLS = %+v, %v", msRLS, err)
	}
	myRLS, err := lookup(t, "mysql").ConfigureSessionTenant(db.Config{URL: "mysql://localhost/app"}, "app.tenant", "acme")
	if err != nil || myRLS.Init[0] != "SET @app_tenant = 'acme'" {
		t.Fatalf("myRLS = %+v, %v", myRLS, err)
	}

	badRLS := New(Config{
		Isolation: SharedSchema{
			PostgresRLS:     true,
			SessionVariable: "invalid_without_dot; DROP TABLE users",
		},
	})
	if badRLS.configErr == nil {
		t.Fatal("expected invalid PostgresRLS SessionVariable to fail validation")
	}

}
