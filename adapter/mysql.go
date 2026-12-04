package adapter

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

type mysqlAdapter struct {
	mariaDB bool
}

func (mysqlAdapter) IsFileBased() bool { return false }

func (mysqlAdapter) QuoteIdentifier(id string) string {
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}

var defaultMySQLGrants = []string{
	"ALTER", "ALTER ROUTINE", "CREATE", "CREATE ROUTINE", "CREATE TEMPORARY TABLES",
	"CREATE VIEW", "DELETE", "DROP", "EVENT", "EXECUTE", "INDEX", "INSERT",
	"LOCK TABLES", "REFERENCES", "SELECT", "SHOW VIEW", "TRIGGER", "UPDATE",
}

func (a mysqlAdapter) CreateDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	if scheme, _ := Scheme(cfg.URL); scheme == "mysql" || scheme == "mariadb" {
		return db.CreateDatabase(ctx, cfg, drivers...)
	}
	adminConn, dbName, err := openAdminPoolWithPath(cfg, "/", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+a.QuoteIdentifier(dbName))
	return err
}

func (a mysqlAdapter) DropDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	adminConn, dbName, err := openAdminPoolWithPath(cfg, "/", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "DROP DATABASE IF EXISTS "+a.QuoteIdentifier(dbName))
	return err
}

func (a mysqlAdapter) CreateUser(ctx context.Context, adminCfg db.Config, tenantCfg db.Config, drivers []db.Driver) error {
	user, password, dbName, err := Credentials(tenantCfg.URL)
	if err != nil {
		return err
	}
	adminConn, _, err := openAdminPoolWithPath(adminCfg, "/", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	quotedUser := a.QuoteIdentifier(user)
	escapedPass := strings.ReplaceAll(password, "'", "''")
	if _, err := adminConn.ExecContext(ctx, fmt.Sprintf("CREATE USER IF NOT EXISTS %s@'%%' IDENTIFIED BY '%s'", quotedUser, escapedPass)); err != nil {
		return err
	}
	grants := strings.Join(defaultMySQLGrants, ", ")
	_, err = adminConn.ExecContext(ctx, fmt.Sprintf("GRANT %s ON %s.* TO %s@'%%'", grants, a.QuoteIdentifier(dbName), quotedUser))
	return err
}

func (a mysqlAdapter) DropUser(ctx context.Context, adminCfg db.Config, tenantCfg db.Config, drivers []db.Driver) error {
	user, _, _, err := Credentials(tenantCfg.URL)
	if err != nil {
		return err
	}
	adminConn, _, err := openAdminPoolWithPath(adminCfg, "/", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, fmt.Sprintf("DROP USER IF EXISTS %s@'%%'", a.QuoteIdentifier(user)))
	return err
}

func (a mysqlAdapter) CreateSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	adminConn, _, err := openAdminPoolWithPath(baseCfg, "/", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+a.QuoteIdentifier(schemaName))
	return err
}

func (a mysqlAdapter) DropSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	adminConn, _, err := openAdminPoolWithPath(baseCfg, "/", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "DROP SCHEMA IF EXISTS "+a.QuoteIdentifier(schemaName))
	return err
}

func (a mysqlAdapter) ConfigureSchema(baseCfg db.Config, schemaName string, _ []string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	rewritten, err := ReplaceDatabase(baseCfg.URL, schemaName)
	if err != nil {
		return db.Config{}, err
	}
	out.URL = rewritten
	if baseCfg.WriteURL != "" {
		writeURL, wErr := ReplaceDatabase(baseCfg.WriteURL, schemaName)
		if wErr != nil {
			return db.Config{}, wErr
		}
		out.WriteURL = writeURL
	}
	out.Init = append(out.Init, "USE "+a.QuoteIdentifier(schemaName))
	return out, nil
}

func (mysqlAdapter) ConfigureSessionTenant(baseCfg db.Config, variable string, tenantID string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	varName := strings.ReplaceAll(variable, ".", "_")
	if err := ValidateIdentifier(varName); err != nil {
		return db.Config{}, err
	}
	escaped := strings.ReplaceAll(tenantID, "'", "''")
	out.Init = append(out.Init, fmt.Sprintf("SET @%s = '%s'", varName, escaped))
	return out, nil
}
