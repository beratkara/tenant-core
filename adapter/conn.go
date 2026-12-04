package adapter

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"go.laravel.com/db"
)

// Scheme extracts the lowercase scheme of a database URL (such as "sqlite",
// "postgres", "postgresql", "mysql", "mariadb", "sqlserver", or "clickhouse").
func Scheme(rawURL string) (string, error) {
	scheme, _, ok := strings.Cut(rawURL, ":")
	if !ok || scheme == "" {
		return "", fmt.Errorf("tenant-core: invalid database URL %q", rawURL)
	}
	return strings.ToLower(scheme), nil
}

// filePathFromURL extracts the filesystem path from a file-backed database URL,
// returning ("", true) for in-memory URLs.
func filePathFromURL(rawURL string) (path string, inMemory bool) {
	rest := rawURL
	if idx := strings.Index(rest, ":"); idx >= 0 {
		rest = rest[idx+1:]
	}
	rest = strings.TrimPrefix(rest, "//")
	filePath, _, _ := strings.Cut(rest, "?")
	if filePath == ":memory:" || strings.TrimSpace(filePath) == "" {
		return "", true
	}
	return filePath, false
}

// removeFiles removes a local database file along with any WAL, SHM, or
// journal sidecar files, ignoring missing files.
func removeFiles(filePath string) error {
	var errs []error
	for _, suffix := range []string{"", "-wal", "-shm", ".wal"} {
		err := os.Remove(filePath + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ReplaceDatabase returns rawURL with its path set to the database dbName.
func ReplaceDatabase(rawURL string, dbName string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("tenant-core: invalid database URL: %w", err)
	}
	parsed.Path = "/" + dbName
	return parsed.String(), nil
}

func cloneDBConfig(cfg db.Config) db.Config {
	out := cfg
	out.Init = slices.Clone(cfg.Init)
	out.ReadHosts = slices.Clone(cfg.ReadHosts)
	return out
}

func openSingleConn(cfg db.Config, drivers []db.Driver) (*db.DB, error) {
	single := cloneDBConfig(cfg)
	single.MaxConnections = 1
	single.ReadHosts = nil
	return db.Open(single, drivers...)
}

func openAdminPoolWithPath(cfg db.Config, adminPath string, drivers []db.Driver) (*db.DB, string, error) {
	parsed, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, "", fmt.Errorf("tenant-core: invalid database URL: %w", err)
	}
	dbName := strings.TrimPrefix(parsed.Path, "/")
	if dbName == "" {
		return nil, "", errors.New("tenant-core: database URL does not name a target database")
	}

	adminURL := *parsed
	adminURL.Path = adminPath

	adminCfg := cloneDBConfig(cfg)
	adminCfg.URL = adminURL.String()
	adminCfg.WriteURL = ""
	adminCfg.ReadHosts = nil
	adminCfg.Init = nil
	adminCfg.MaxConnections = 1

	conn, err := db.Open(adminCfg, drivers...)
	if err != nil {
		return nil, "", err
	}
	return conn, dbName, nil
}

func openSQLServerAdminPool(cfg db.Config, drivers []db.Driver) (*db.DB, string, error) {
	parsed, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, "", fmt.Errorf("tenant-core: invalid SQL Server URL: %w", err)
	}

	query := parsed.Query()
	dbName := query.Get("database")
	if dbName == "" {
		dbName = strings.TrimPrefix(parsed.Path, "/")
	}
	if dbName == "" {
		return nil, "", errors.New("tenant-core: SQL Server URL does not specify a database")
	}

	adminURL := *parsed
	if query.Get("database") != "" {
		query.Set("database", "master")
		adminURL.RawQuery = query.Encode()
	} else {
		adminURL.Path = "/master"
	}

	adminCfg := cloneDBConfig(cfg)
	adminCfg.URL = adminURL.String()
	adminCfg.WriteURL = ""
	adminCfg.ReadHosts = nil
	adminCfg.Init = nil
	adminCfg.MaxConnections = 1

	conn, err := db.Open(adminCfg, drivers...)
	if err != nil {
		return nil, "", err
	}
	return conn, dbName, nil
}

// Credentials returns the user name, password, and database name in a
// database URL, rejecting user names that are not safe SQL identifiers.
func Credentials(rawURL string) (user string, password string, dbName string, err error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", "", "", fmt.Errorf("tenant-core: invalid database URL: %w", err)
	}
	if parsed.User == nil || parsed.User.Username() == "" {
		return "", "", "", errors.New("tenant-core: database URL does not contain a username")
	}
	user = parsed.User.Username()
	password, _ = parsed.User.Password()
	dbName = strings.TrimPrefix(parsed.Path, "/")
	if err := ValidateIdentifier(user); err != nil {
		return "", "", "", fmt.Errorf("tenant-core: unsafe database username %q: %w", user, err)
	}
	return user, password, dbName, nil
}

func canReachDatabase(ctx context.Context, cfg db.Config, drivers []db.Driver) bool {
	conn, err := openSingleConn(cfg, drivers)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(ctx, "select 1")
	return err == nil
}
