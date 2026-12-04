package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.laravel.com/db"
)

type libsqlAdapter struct{}

func (libsqlAdapter) IsFileBased() bool { return false }

func (libsqlAdapter) QuoteIdentifier(id string) string {
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

func (libsqlAdapter) CreateDatabase(_ context.Context, _ db.Config, _ []db.Driver) error {
	return nil
}

func (libsqlAdapter) DropDatabase(_ context.Context, _ db.Config, _ []db.Driver) error {
	return nil
}

func (libsqlAdapter) CreateUser(context.Context, db.Config, db.Config, []db.Driver) error {
	return fmt.Errorf("%w: libSQL/Turso database users are managed by the provider", ErrUnsupported)
}

func (libsqlAdapter) DropUser(_ context.Context, _ db.Config, _ db.Config, _ []db.Driver) error {
	return nil
}

func (libsqlAdapter) CreateSchema(_ context.Context, _ db.Config, _ string, _ []db.Driver) error {
	return errors.New("tenant-core: remote libsql/turso uses SeparateDatabase (one database URL per tenant) or SharedSchema")
}

func (libsqlAdapter) DropSchema(_ context.Context, _ db.Config, _ string, _ []db.Driver) error {
	return nil
}

func (libsqlAdapter) ConfigureSchema(_ db.Config, _ string, _ []string) (db.Config, error) {
	return db.Config{}, errors.New("tenant-core: remote libsql/turso uses SeparateDatabase or SharedSchema")
}

func (libsqlAdapter) ConfigureSessionTenant(db.Config, string, string) (db.Config, error) {
	return db.Config{}, fmt.Errorf("%w: libSQL/Turso has no session variables for row-level security", ErrUnsupported)
}
