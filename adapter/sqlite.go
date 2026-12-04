package adapter

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"go.laravel.com/db"
)

type sqliteAdapter struct {
	defaultExt string
}

func (sqliteAdapter) IsFileBased() bool { return true }

func (sqliteAdapter) QuoteIdentifier(id string) string {
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

func (sqliteAdapter) CreateDatabase(_ context.Context, _ db.Config, _ []db.Driver) error {
	// File-backed engines create the file automatically on Open.
	return nil
}

func (sqliteAdapter) DropDatabase(_ context.Context, cfg db.Config, _ []db.Driver) error {
	path, inMemory := filePathFromURL(cfg.URL)
	if inMemory {
		return nil
	}
	return removeFiles(path)
}

func (sqliteAdapter) CreateUser(_ context.Context, _ db.Config, _ db.Config, _ []db.Driver) error {
	return nil
}

func (sqliteAdapter) DropUser(_ context.Context, _ db.Config, _ db.Config, _ []db.Driver) error {
	return nil
}

func (a sqliteAdapter) CreateSchema(_ context.Context, baseCfg db.Config, schemaName string, _ []db.Driver) error {
	_, err := a.deriveSchemaFileURL(baseCfg.URL, schemaName)
	return err
}

func (a sqliteAdapter) DropSchema(_ context.Context, baseCfg db.Config, schemaName string, _ []db.Driver) error {
	derivedURL, err := a.deriveSchemaFileURL(baseCfg.URL, schemaName)
	if err != nil {
		return err
	}
	path, inMemory := filePathFromURL(derivedURL)
	if inMemory {
		return nil
	}
	return removeFiles(path)
}

func (a sqliteAdapter) ConfigureSchema(baseCfg db.Config, schemaName string, _ []string) (db.Config, error) {
	derivedURL, err := a.deriveSchemaFileURL(baseCfg.URL, schemaName)
	if err != nil {
		return db.Config{}, err
	}
	out := cloneDBConfig(baseCfg)
	out.URL = derivedURL
	return out, nil
}

func (sqliteAdapter) ConfigureSessionTenant(db.Config, string, string) (db.Config, error) {
	return db.Config{}, fmt.Errorf("%w: SQLite has no session variables for row-level security; use SharedSchema without SessionRLS", ErrUnsupported)
}

func (a sqliteAdapter) deriveSchemaFileURL(baseURL string, schemaName string) (string, error) {
	scheme, rest, ok := strings.Cut(baseURL, ":")
	if !ok {
		return "", fmt.Errorf("tenant-core: invalid file database URL %q", baseURL)
	}
	hasDoubleSlash := strings.HasPrefix(rest, "//")
	trimmed := strings.TrimPrefix(rest, "//")
	filePath, query, hasQuery := strings.Cut(trimmed, "?")

	if filePath == ":memory:" || strings.TrimSpace(filePath) == "" {
		return "", errors.New("tenant-core: SeparateSchema on file-based engines requires a file path rather than :memory:")
	}

	ext := filepath.Ext(filePath)
	stem := strings.TrimSuffix(filePath, ext)
	if ext == "" {
		if a.defaultExt != "" {
			ext = a.defaultExt
		} else {
			ext = ".sqlite"
		}
	}
	derived := stem + "." + schemaName + ext

	prefix := scheme + ":"
	if hasDoubleSlash {
		prefix = scheme + "://"
	}
	if hasQuery {
		return prefix + derived + "?" + query, nil
	}
	return prefix + derived, nil
}
