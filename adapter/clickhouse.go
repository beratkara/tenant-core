package adapter

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

type clickHouseAdapter struct{}

func (clickHouseAdapter) IsFileBased() bool { return false }

func (clickHouseAdapter) QuoteIdentifier(id string) string {
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}

func (a clickHouseAdapter) CreateDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	adminConn, dbName, err := openAdminPoolWithPath(cfg, "/default", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+a.QuoteIdentifier(dbName))
	return err
}

func (a clickHouseAdapter) DropDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	adminConn, dbName, err := openAdminPoolWithPath(cfg, "/default", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "DROP DATABASE IF EXISTS "+a.QuoteIdentifier(dbName))
	return err
}

func (clickHouseAdapter) CreateUser(context.Context, db.Config, db.Config, []db.Driver) error {
	return fmt.Errorf("%w: CreateDatabaseUser is not implemented for ClickHouse", ErrUnsupported)
}

func (clickHouseAdapter) DropUser(_ context.Context, _ db.Config, _ db.Config, _ []db.Driver) error {
	return nil
}

func (a clickHouseAdapter) CreateSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	adminConn, _, err := openAdminPoolWithPath(baseCfg, "/default", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+a.QuoteIdentifier(schemaName))
	return err
}

func (a clickHouseAdapter) DropSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	adminConn, _, err := openAdminPoolWithPath(baseCfg, "/default", drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "DROP DATABASE IF EXISTS "+a.QuoteIdentifier(schemaName))
	return err
}

func (a clickHouseAdapter) ConfigureSchema(baseCfg db.Config, schemaName string, _ []string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	rewritten, err := ReplaceDatabase(baseCfg.URL, schemaName)
	if err != nil {
		return db.Config{}, err
	}
	out.URL = rewritten
	out.Init = append(out.Init, "USE "+a.QuoteIdentifier(schemaName))
	return out, nil
}

func (clickHouseAdapter) ConfigureSessionTenant(baseCfg db.Config, variable string, tenantID string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	varName := strings.ReplaceAll(variable, ".", "_")
	if err := ValidateIdentifier(varName); err != nil {
		return db.Config{}, err
	}
	escaped := strings.ReplaceAll(tenantID, "'", "''")
	out.Init = append(out.Init, fmt.Sprintf("SET custom_%s = '%s'", varName, escaped))
	return out, nil
}
