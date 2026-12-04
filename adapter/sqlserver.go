package adapter

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

type sqlServerAdapter struct{}

func (sqlServerAdapter) IsFileBased() bool { return false }

func (sqlServerAdapter) QuoteIdentifier(id string) string {
	return "[" + strings.ReplaceAll(id, "]", "]]") + "]"
}

func (a sqlServerAdapter) CreateDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	adminConn, dbName, err := openSQLServerAdminPool(cfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	escaped := strings.ReplaceAll(dbName, "'", "''")
	stmt := fmt.Sprintf("IF DB_ID(N'%s') IS NULL CREATE DATABASE %s", escaped, a.QuoteIdentifier(dbName))
	_, err = adminConn.ExecContext(ctx, stmt)
	return err
}

func (a sqlServerAdapter) DropDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) error {
	adminConn, dbName, err := openSQLServerAdminPool(cfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = adminConn.Close() }()

	_, err = adminConn.ExecContext(ctx, "DROP DATABASE IF EXISTS "+a.QuoteIdentifier(dbName))
	return err
}

func (sqlServerAdapter) CreateUser(context.Context, db.Config, db.Config, []db.Driver) error {
	return fmt.Errorf("%w: CreateDatabaseUser is not implemented for SQL Server", ErrUnsupported)
}

func (sqlServerAdapter) DropUser(_ context.Context, _ db.Config, _ db.Config, _ []db.Driver) error {
	return nil
}

func (a sqlServerAdapter) CreateSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	conn, err := openSingleConn(baseCfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	escaped := strings.ReplaceAll(schemaName, "'", "''")
	stmt := fmt.Sprintf("IF SCHEMA_ID(N'%s') IS NULL EXEC('CREATE SCHEMA %s')", escaped, a.QuoteIdentifier(schemaName))
	_, err = conn.ExecContext(ctx, stmt)
	return err
}

func (a sqlServerAdapter) DropSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	conn, err := openSingleConn(baseCfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, "DROP SCHEMA IF EXISTS "+a.QuoteIdentifier(schemaName))
	return err
}

// ConfigureSchema is unsupported: SQL Server resolves unqualified table names
// through the login user's default schema, which a pooled connection cannot
// switch per tenant, so unqualified queries would reach dbo for every tenant.
// Use SeparateDatabase (or SharedSchema) on SQL Server.
func (sqlServerAdapter) ConfigureSchema(db.Config, string, []string) (db.Config, error) {
	return db.Config{}, fmt.Errorf("%w: SeparateSchema cannot isolate tenants on SQL Server; use SeparateDatabase", ErrUnsupported)
}

func (sqlServerAdapter) ConfigureSessionTenant(baseCfg db.Config, variable string, tenantID string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	escapedKey := strings.ReplaceAll(variable, "'", "''")
	escapedVal := strings.ReplaceAll(tenantID, "'", "''")
	out.Init = append(out.Init, fmt.Sprintf("EXEC sp_set_session_context @key=N'%s', @value=N'%s'", escapedKey, escapedVal))
	return out, nil
}
