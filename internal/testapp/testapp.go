// Package testapp builds test applications for tenant-core and the packages
// that extend it, as Laravel Go's package guide suggests for a module whose
// packages share a test application.
package testapp

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	tenantcore "github.com/beratkara/tenant-core"
	_ "github.com/mattn/go-sqlite3"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
)

// Driver opens SQLite files on disk, so separate connections (a worker, a
// handler) see each other's committed rows.
type Driver struct{}

// Schemes implements db.Driver.
func (Driver) Schemes() []string { return []string{"sqlite"} }

// Code implements db.Driver.
func (Driver) Code(error) string { return "" }

// Failure implements db.Driver.
func (Driver) Failure(error) db.Failure { return db.OtherFailure }

// Open implements db.Driver.
func (Driver) Open(cfg db.Config) (*sql.DB, db.Dialect, error) {
	pool, err := sql.Open("sqlite3", strings.TrimPrefix(cfg.URL, "sqlite:")+"?_txlock=immediate&_foreign_keys=on&_busy_timeout=5000")
	if err == nil {
		cfg.Apply(pool)
	}
	return pool, db.SQLite, err
}

// Tenancy returns a SharedSchema Manager with central.test as its central
// host, closed when the test ends. edit may change the configuration first.
func Tenancy(t testing.TB, edit ...func(*tenantcore.Config)) *tenantcore.Manager {
	t.Helper()
	cfg := tenantcore.Config{
		CentralHosts: []string{"central.test"},
		Drivers:      []db.Driver{Driver{}},
		Isolation:    tenantcore.SharedSchema{},
	}
	for _, e := range edit {
		e(&cfg)
	}
	m := tenantcore.New(cfg)
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// New builds an application with packages installed on a fresh SQLite
// catalogue, runs its migrations, and returns the test client. Options in
// with apply after the defaults, so a test can override them.
func New(t testing.TB, packages []laravel.Package, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(t.TempDir(), "catalog.sqlite")
	client := laraveltest.New(t, laravel.Options{
		Config:   cfg,
		Drivers:  []db.Driver{Driver{}},
		Packages: packages,
	}, with...)
	client.Command("migrate --force").AssertSuccessful()
	return client
}

// Routes installs web routes.
func Routes(web func(route *routing.Router)) laraveltest.Option {
	return laraveltest.OptionFunc(func(_ testing.TB, o *laravel.Options) {
		o.Routes.Web = func(route *routing.Router, _ *config.Config) { web(route) }
	})
}

// API installs stateless API routes under /api.
func API(api func(route *routing.Router)) laraveltest.Option {
	return laraveltest.OptionFunc(func(_ testing.TB, o *laravel.Options) {
		o.Routes.API = func(route *routing.Router, _ *config.Config) { api(route) }
	})
}
