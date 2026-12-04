// Package modules is the tenant-core feature for time-bounded, per-tenant
// module entitlements (a tenant may use "fleet" until a date, for example).
//
// It is a Laravel package. Install it after tenant-core in
// laravel.Options.Packages:
//
//	Packages: []laravel.Package{tenancy, modules.New()},
//
// It brings its own central table, the tenant-core:module:enable, :disable,
// and :list commands, the [Require] route middleware, and the [Enabled] and
// [Disabled] events. Leave it out and none of them exist.
package modules

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/modules/migrations"
	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

// ErrDisabled is returned when a module is not enabled for a tenant, or is
// outside its validity window. It renders as 403 Forbidden.
var ErrDisabled = tenantcore.NewError("tenant-core: module is not enabled for this tenant", http.StatusForbidden)

// Modules is the package and its service. Get it with [From].
type Modules struct{}

// New returns the package, for laravel.Options.Packages.
func New() *Modules { return &Modules{} }

// Register implements laravel.Package.
func (mod *Modules) Register(app *laravel.Registrar) error {
	app.Services(mod)
	app.Migrations(migrations.All...)
	app.Commands(&enableCommand{}, &disableCommand{}, &listCommand{})
	app.Errors(web.Errors{Ignore: func(err error) bool { return errors.Is(err, ErrDisabled) }})
	return nil
}

// From returns the Modules installed on ctx's application. It panics when the
// feature is not installed.
func From(ctx context.Context) *Modules {
	return laravel.ServicesOf[*Modules](ctx)
}

// Module is a tenant's entitlement to one module.
type Module struct {
	TenantID  string     `json:"tenant_id"`
	Key       string     `json:"module_key"`
	Enabled   bool       `json:"enabled"`
	StartsAt  *time.Time `json:"starts_at,omitempty"`
	EndsAt    *time.Time `json:"ends_at,omitempty"`
	Note      string     `json:"note,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ActiveAt reports whether the module is enabled and inside its
// [StartsAt, EndsAt) window at now.
func (m Module) ActiveAt(now time.Time) bool {
	if !m.Enabled {
		return false
	}
	if m.StartsAt != nil && now.Before(*m.StartsAt) {
		return false
	}
	if m.EndsAt != nil && !now.Before(*m.EndsAt) {
		return false
	}
	return true
}

// ExpiredAt reports whether the module is still marked enabled but its EndsAt
// has passed at now, so a UI can tell an expired trial from a disabled module.
func (m Module) ExpiredAt(now time.Time) bool {
	return m.Enabled && m.EndsAt != nil && !now.Before(*m.EndsAt)
}

// DaysLeftAt returns the whole days left until EndsAt at now, or nil when the
// module never expires.
func (m Module) DaysLeftAt(now time.Time) *int {
	if m.EndsAt == nil {
		return nil
	}
	days := max(0, int(math.Ceil(m.EndsAt.Sub(now).Hours()/24)))
	return &days
}

// Option customizes [Modules.Enable].
type Option func(*options)

type options struct {
	startsAt *time.Time
	endsAt   *time.Time
	note     string
}

// Window sets the optional start and end of the entitlement.
func Window(startsAt, endsAt *time.Time) Option {
	return func(o *options) { o.startsAt, o.endsAt = startsAt, endsAt }
}

// Note attaches an administrative note to the entitlement.
func Note(note string) Option {
	return func(o *options) { o.note = strings.TrimSpace(note) }
}

// Enabled is dispatched after a module is enabled for a tenant.
type Enabled struct {
	TenantID string
	Key      string
}

// Disabled is dispatched after a module is disabled for a tenant.
type Disabled struct {
	TenantID string
	Key      string
}

type row struct {
	TenantID  string     `db:"tenant_id"`
	Key       string     `db:"module_key"`
	Enabled   bool       `db:"enabled"`
	StartsAt  *time.Time `db:"starts_at"`
	EndsAt    *time.Time `db:"ends_at"`
	Note      string     `db:"note"`
	CreatedAt *time.Time `db:"created_at"`
	UpdatedAt *time.Time `db:"updated_at"`
}

func (r row) module() Module {
	m := Module{TenantID: r.TenantID, Key: r.Key, Enabled: r.Enabled, StartsAt: r.StartsAt, EndsAt: r.EndsAt, Note: r.Note}
	if r.CreatedAt != nil {
		m.CreatedAt = *r.CreatedAt
	}
	if r.UpdatedAt != nil {
		m.UpdatedAt = *r.UpdatedAt
	}
	return m
}

const columns = "tenant_id, module_key, enabled, starts_at, ends_at, note, created_at, updated_at"

func normalizeKey(key string) (string, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	if err := tenantcore.ValidateID(key); err != nil {
		return "", err
	}
	return key, nil
}

// Enable grants, or updates, tenantID's entitlement to key.
func (*Modules) Enable(ctx context.Context, tenantID, key string, opts ...Option) (Module, error) {
	key, err := normalizeKey(key)
	if err != nil {
		return Module{}, err
	}
	central := tenantcore.Central(ctx)
	if _, err := tenantcore.From(ctx).Find(central, tenantID); err != nil {
		return Module{}, err
	}

	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	now := tenantcore.Now(central)
	_, err = db.Table(migrations.Table).Upsert(tenantcore.CentralWriter(central), []db.Values{{
		"tenant_id":  tenantID,
		"module_key": key,
		"enabled":    true,
		"starts_at":  o.startsAt,
		"ends_at":    o.endsAt,
		"note":       o.note,
		"created_at": now,
		"updated_at": now,
	}}, []string{"tenant_id", "module_key"}, []string{"enabled", "starts_at", "ends_at", "note", "updated_at"})
	if err != nil {
		return Module{}, err
	}
	tenantcore.Dispatch(central, Enabled{TenantID: tenantID, Key: key})
	return getModule(central, tenantID, key)
}

// Disable turns key off for tenantID, keeping the row as an audit record.
func (*Modules) Disable(ctx context.Context, tenantID, key string) error {
	key, err := normalizeKey(key)
	if err != nil {
		return err
	}
	central := tenantcore.Central(ctx)
	_, err = db.Table(migrations.Table).
		WhereEq("tenant_id", tenantID).
		WhereEq("module_key", key).
		Update(tenantcore.CentralWriter(central), db.Values{"enabled": false, "updated_at": tenantcore.Now(central)})
	if err != nil {
		return err
	}
	tenantcore.Dispatch(central, Disabled{TenantID: tenantID, Key: key})
	return nil
}

// Get returns tenantID's entitlement to key, or [ErrDisabled] when it has
// none.
func (*Modules) Get(ctx context.Context, tenantID, key string) (Module, error) {
	key, err := normalizeKey(key)
	if err != nil {
		return Module{}, err
	}
	return getModule(ctx, tenantID, key)
}

func getModule(ctx context.Context, tenantID, key string) (Module, error) {
	r, err := db.SelectOne[row](
		tenantcore.CentralWriter(ctx),
		"select "+columns+" from "+migrations.Table+" where tenant_id = ? and module_key = ?",
		tenantID, key,
	)
	if db.IsNotFound(err) {
		return Module{}, ErrDisabled
	}
	if err != nil {
		return Module{}, err
	}
	return r.module(), nil
}

// List returns every entitlement of tenantID ordered by key.
func (*Modules) List(ctx context.Context, tenantID string) ([]Module, error) {
	rows, err := db.Select[row](
		tenantcore.CentralWriter(ctx),
		"select "+columns+" from "+migrations.Table+" where tenant_id = ? order by module_key",
		tenantID,
	)
	if err != nil {
		return nil, err
	}
	out := make([]Module, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.module())
	}
	return out, nil
}

// Active reports whether key is enabled and inside its window for tenantID.
func (mod *Modules) Active(ctx context.Context, tenantID, key string) (bool, error) {
	m, err := mod.Get(ctx, tenantID, key)
	if errors.Is(err, ErrDisabled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return m.ActiveAt(tenantcore.Now(ctx)), nil
}
