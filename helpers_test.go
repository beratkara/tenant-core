package tenantcore_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/beratkara/tenant-core/internal/testapp"

	tenantcore "github.com/beratkara/tenant-core"
	_ "github.com/mattn/go-sqlite3"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

type Note struct {
	ID   int64
	Body string
}

type AppendNote struct {
	tenantcore.Job
	NoteID int64
}

func (j AppendNote) Handle(ctx context.Context) error {
	_, err := db.Exec(ctx, "update notes set body = body || ? where id = ?", "/done", j.NoteID)
	return err
}

type CountTenants struct{}

func (CountTenants) Handle(ctx context.Context) error {
	if _, ok := tenantcore.Current(ctx); ok {
		return errors.New("central job inherited a tenant")
	}
	_, err := db.Exec(ctx, "insert into counts(total) select count(*) from tenant_core_tenants")
	return err
}

type fixture struct {
	t       *testing.T
	app     *laravel.App
	manager *tenantcore.Manager
	ctx     context.Context
}

func start(t *testing.T, edit func(*tenantcore.Config)) *fixture {
	t.Helper()
	return startAt(t, t.TempDir(), edit)
}

func startAt(t *testing.T, dir string, edit func(*tenantcore.Config)) *fixture {
	t.Helper()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "catalog.sqlite")
	cfg.Queue.Default = "database"
	opts := tenantcore.Config{
		CentralHosts: []string{"central.test"},
		Drivers:      []db.Driver{testapp.Driver{}},
		Database: func(_ context.Context, id string) (db.Config, error) {
			return db.Config{URL: "sqlite:" + filepath.Join(dir, id+".sqlite")}, nil
		},
		Migrations: []db.Migration{{Name: "create_notes", Run: func(ctx context.Context) error {
			if _, err := db.Exec(ctx, "create table notes (id integer primary key, body text not null)"); err != nil {
				return err
			}
			id, _ := tenantcore.Current(ctx)
			return model.Create(ctx, &Note{ID: 1, Body: id})
		}}},
	}
	if edit != nil {
		edit(&opts)
	}
	m := tenantcore.New(opts)
	app, err := laravel.New(laravel.Options{
		Config: cfg, Drivers: opts.Drivers, Packages: []laravel.Package{m},
		Jobs: []any{AppendNote{}, CountTenants{}},
		Migrations: []db.Migration{
			{Name: "central_jobs", Run: queue.CreateTables},
			{Name: "central_counts", Run: func(ctx context.Context) error {
				_, err := db.Exec(ctx, "create table counts(total integer)")
				return err
			}},
		},
		Routes: laravel.Routes{Web: routes},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(m.Close(), app.Close()); err != nil {
			t.Error(err)
		}
	})
	f := &fixture{t, app, m, app.Context(t.Context())}
	f.mustCall("migrate", "--force")
	return f
}

func routes(router *routing.Router, _ *config.Config) {
	tenant := router.Middleware(tenantcore.TenantOnly{})
	tenant.Get("/note", func(r *web.Request) *web.Response {
		n, err := model.Find[Note](r, 1)
		if err != nil {
			return web.Fail(err)
		}
		return web.Text(n.Body)
	})
	tenant.Get("/visit", func(r *web.Request) *web.Response {
		value, _ := r.Session().Get("visitor").(string)
		id, _ := tenantcore.Current(r)
		r.Session().Put("visitor", id)
		return web.Text(value)
	})
	tenant.Get("/enqueue", func(r *web.Request) *web.Response {
		id, _ := tenantcore.Current(r)
		_, err := queue.Dispatch(r, AppendNote{Job: tenantcore.Job{TenantID: id}, NoteID: 1})
		if err != nil {
			return web.Fail(err)
		}
		return web.Text("queued")
	})
	router.Get("/admin", func(*web.Request) *web.Response { return web.Text("central") }).Middleware(tenantcore.CentralOnly{})
}

func (f *fixture) call(args ...string) (string, error) {
	var out bytes.Buffer
	err := f.app.Call(f.ctx, console.New(nil, &out, &out), args...)
	return out.String(), err
}
func (f *fixture) mustCall(args ...string) string {
	f.t.Helper()
	out, err := f.call(args...)
	if err != nil {
		f.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func (f *fixture) get(host, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://"+host+path, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.app.ServeHTTP(w, r)
	return w
}
func check(t *testing.T, w *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if w.Code != status || status == 200 && w.Body.String() != body {
		t.Errorf("HTTP %d %q, want %d %q", w.Code, w.Body.String(), status, body)
	}
}
