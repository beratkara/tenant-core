package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

type oracleAdapter struct{}

func (oracleAdapter) IsFileBased() bool { return false }

func (oracleAdapter) QuoteIdentifier(id string) string {
	return `"` + strings.ReplaceAll(strings.ToUpper(id), `"`, `""`) + `"`
}

func (oracleAdapter) CreateDatabase(_ context.Context, _ db.Config, _ []db.Driver) error {
	return errors.New("tenant-core: Oracle uses SeparateSchema (schemas/users inside a PDB) or SharedSchema")
}

func (oracleAdapter) DropDatabase(_ context.Context, _ db.Config, _ []db.Driver) error {
	return nil
}

func (oracleAdapter) CreateUser(context.Context, db.Config, db.Config, []db.Driver) error {
	return fmt.Errorf("%w: Oracle uses SeparateSchema, where each schema is a user", ErrUnsupported)
}

func (oracleAdapter) DropUser(_ context.Context, _ db.Config, _ db.Config, _ []db.Driver) error {
	return nil
}

func (a oracleAdapter) CreateSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	conn, err := openSingleConn(baseCfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, "CREATE USER "+a.QuoteIdentifier(schemaName)+" NO AUTHENTICATION QUOTA UNLIMITED ON USERS")
	return err
}

func (a oracleAdapter) DropSchema(ctx context.Context, baseCfg db.Config, schemaName string, drivers []db.Driver) error {
	conn, err := openSingleConn(baseCfg, drivers)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, "DROP USER "+a.QuoteIdentifier(schemaName)+" CASCADE")
	return err
}

func (a oracleAdapter) ConfigureSchema(baseCfg db.Config, schemaName string, _ []string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	out.Init = append(out.Init, "ALTER SESSION SET CURRENT_SCHEMA = "+a.QuoteIdentifier(schemaName))
	return out, nil
}

// ConfigureSessionTenant sets the session's CLIENT_IDENTIFIER, which Oracle
// VPD policies read with SYS_CONTEXT('USERENV', 'CLIENT_IDENTIFIER'); the
// SessionVariable name does not apply on Oracle.
func (oracleAdapter) ConfigureSessionTenant(baseCfg db.Config, _ string, tenantID string) (db.Config, error) {
	out := cloneDBConfig(baseCfg)
	escaped := strings.ReplaceAll(tenantID, "'", "''")
	out.Init = append(out.Init, fmt.Sprintf("BEGIN DBMS_SESSION.SET_IDENTIFIER('%s'); END;", escaped))
	return out, nil
}
