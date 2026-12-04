package adapter

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

type postgresAdapter struct {
	cockroach bool
}

func (postgresAdapter) IsFileBased() bool { return false }

func (postgresAdapter) QuoteIdentifier(id string) string {
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

func (a postgresAdapter) CreateDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	if !a.cockroach {
		if scheme, _ := Scheme(cfg.URL); scheme == "postgres" || scheme == "postgresql" {
			return db.CreateDatabase(ctx, cfg, drivers...)
		}
	}

	adminConn, dbName, err := openAdminPoolWithPath(cfg, "/postgres", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	if a.cockroach {
		_, err = adminConn.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+a.QuoteIdentifier(dbName))
		return err
	}

	_, err = adminConn.ExecContext(ctx, "CREATE DATABASE "+a.QuoteIdentifier(dbName))
	if err != nil && canReachDatabase(ctx, cfg, drivers) {
		return nil
	}
	return err
}

func (a postgresAdapter) DropDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	adminConn, dbName, err := openAdminPoolWithPath(cfg, "/postgres", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	quoted := a.QuoteIdentifier(dbName)
	if !a.cockroach {
		if _, err := adminConn.ExecContext(ctx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)"); err == nil {
			return nil
		}
	}
	_, err = adminConn.ExecContext(ctx, "DROP DATABASE IF EXISTS "+quoted)
	return err
}

func (a postgresAdapter) CreateUser(ctx context.Context, adminCfg db.Config, tenantCfg db.Config, drivers []db.Driver) error {
	user, password, dbName, err := Credentials(tenantCfg.URL)
	if err != nil {
		return err
	}
	adminConn, _, err := openAdminPoolWithPath(adminCfg, "/postgres", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	quotedUser := a.QuoteIdentifier(user)
	escapedPass := strings.ReplaceAll(password, "'", "''")
	_, err = adminConn.ExecContext(ctx, fmt.Sprintf("CREATE ROLE %s WITH LOGIN PASSWORD '%s'", quotedUser, escapedPass))
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "already exists") {
		return err
	}
	if dbName == "" {
		return nil
	}
	quotedDB := a.QuoteIdentifier(dbName)
	if _, err := adminConn.ExecContext(ctx, fmt.Sprintf("GRANT ALL PRIVILEGES ON DATABASE %s TO %s", quotedDB, quotedUser)); err != nil {
		return err
	}
	if a.cockroach {
		return nil
	}
	// PostgreSQL 15+ no longer lets every role create tables in the public
	// schema; the database owner (and so the owner of public) may. Making the
	// tenant role the owner lets its migrations create tables.
	_, err = adminConn.ExecContext(ctx, fmt.Sprintf("ALTER DATABASE %s OWNER TO %s", quotedDB, quotedUser))
	return err
}

func (a postgresAdapter) DropUser(ctx context.Context, adminCfg db.Config, tenantCfg db.Config, drivers []db.Driver) error {
	user, _, _, err := Credentials(tenantCfg.URL)
	if err != nil {
		return err
	}
	adminConn, _, err := openAdminPoolWithPath(adminCfg, "/postgres", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "DROP ROLE IF EXISTS "+a.QuoteIdentifier(user))
	return err
}

func (a postgresAdapter) CreateSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	conn, err := openSingleConn(baseCfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+a.QuoteIdentifier(schemaName))
	return err
}

func (a postgresAdapter) DropSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	conn, err := openSingleConn(baseCfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, "DROP SCHEMA IF EXISTS "+a.QuoteIdentifier(schemaName)+" CASCADE")
	return err
}

func (a postgresAdapter) ConfigureSchema(baseCfg db.Config, schemaName string, fallbacks []string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	targets := make([]string, 0, 1+len(fallbacks))
	targets = append(targets, a.QuoteIdentifier(schemaName))
	for _, fb := range fallbacks {
		targets = append(targets, a.QuoteIdentifier(fb))
	}
	out.Init = append(out.Init, "SET search_path TO "+strings.Join(targets, ", "))
	return out, nil
}

func (postgresAdapter) ConfigureSessionTenant(baseCfg db.Config, variable string, tenantID string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	escaped := strings.ReplaceAll(tenantID, "'", "''")
	out.Init = append(out.Init, fmt.Sprintf("SET %s = '%s'", variable, escaped))
	return out, nil
}
