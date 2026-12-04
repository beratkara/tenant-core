// Package maintenance is the tenant-core feature for per-tenant maintenance
// mode: one tenant answers 503 Service Unavailable while the rest keep
// serving, with an IP allow list, exempt paths, and a Retry-After header.
//
// It is a Laravel package: install maintenance.New() after tenant-core in
// laravel.Options.Packages for the tenant-core:down and tenant-core:up
// commands, and put [Check] on the tenant routes. The state lives in
// Tenant.Data, so the package needs no table.
package maintenance

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	tenantcore "github.com/beratkara/tenant-core"
	laravel "go.laravel.com"
	"go.laravel.com/web"
)

// dataKey is where the settings live in Tenant.Data. It keeps the key the
// core package used, so tenants put down before the split stay down.
const dataKey = tenantcore.InternalPrefix + "maintenance_mode"

// Settings describe one tenant's maintenance mode.
type Settings struct {
	Message           string    `json:"message,omitempty"`
	RetryAfterSeconds int       `json:"retry_after,omitempty"`
	AllowedIPs        []string  `json:"allowed_ips,omitempty"`
	ExceptPaths       []string  `json:"except_paths,omitempty"`
	EnabledAt         time.Time `json:"enabled_at"`
}

// Changed is dispatched when a tenant enters or leaves maintenance mode.
type Changed struct {
	TenantID string
	Enabled  bool
}

// Maintenance is the package.
type Maintenance struct{}

// New returns the package, for laravel.Options.Packages.
func New() *Maintenance { return &Maintenance{} }

// Register implements laravel.Package.
func (mt *Maintenance) Register(app *laravel.Registrar) error {
	app.Services(mt)
	app.Commands(&downCommand{}, &upCommand{})
	return nil
}

// Of returns tenant's maintenance settings and whether it is down.
func Of(tenant tenantcore.Tenant) (Settings, bool) {
	raw, ok := tenant.Data[dataKey]
	if !ok || raw == nil {
		return Settings{}, false
	}
	if s, ok := raw.(Settings); ok {
		return s, true
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return Settings{}, false
	}
	var s Settings
	s.Message, _ = m["message"].(string)
	switch v := m["retry_after"].(type) {
	case float64:
		s.RetryAfterSeconds = int(v)
	case int:
		s.RetryAfterSeconds = v
	}
	s.AllowedIPs = stringList(m["allowed_ips"])
	s.ExceptPaths = stringList(m["except_paths"])
	if ts, ok := m["enabled_at"].(string); ok {
		s.EnabledAt, _ = time.Parse(time.RFC3339Nano, ts)
	}
	return s, true
}

func stringList(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Down puts tenant id into maintenance mode.
func Down(ctx context.Context, id string, s Settings) (tenantcore.Tenant, error) {
	if s.EnabledAt.IsZero() {
		s.EnabledAt = tenantcore.Now(ctx)
	}
	payload := map[string]any{
		"message":      s.Message,
		"retry_after":  s.RetryAfterSeconds,
		"allowed_ips":  slices.Clone(s.AllowedIPs),
		"except_paths": slices.Clone(s.ExceptPaths),
		"enabled_at":   s.EnabledAt.UTC().Format(time.RFC3339Nano),
	}
	tenant, err := tenantcore.From(ctx).UpdateData(ctx, id, map[string]any{dataKey: payload})
	if err == nil {
		tenantcore.Dispatch(tenantcore.Central(ctx), Changed{TenantID: id, Enabled: true})
	}
	return tenant, err
}

// Up brings tenant id out of maintenance mode.
func Up(ctx context.Context, id string) (tenantcore.Tenant, error) {
	tenant, err := tenantcore.From(ctx).UpdateData(ctx, id, map[string]any{dataKey: nil})
	if err == nil {
		tenantcore.Dispatch(tenantcore.Central(ctx), Changed{TenantID: id, Enabled: false})
	}
	return tenant, err
}

// Check is route middleware that answers 503 Service Unavailable (with
// Retry-After when set) while the current tenant is down, unless the client
// IP is allowed or the path is exempt. A request outside a tenant gets 404.
//
//	tenantRoutes.Middleware(maintenance.Check{})
type Check struct{}

// Handle implements web.Middleware.
func (Check) Handle(r *web.Request, next web.Next) *web.Response {
	tenant, ok := tenantcore.CurrentTenant(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	s, down := Of(tenant)
	if !down || ipAllowed(r.IP(), s.AllowedIPs) || (len(s.ExceptPaths) > 0 && r.Is(s.ExceptPaths...)) {
		return next(r)
	}
	res := web.Abort(http.StatusServiceUnavailable)
	if s.Message != "" {
		res = web.Abortf(http.StatusServiceUnavailable, "%s", s.Message)
	}
	if s.RetryAfterSeconds > 0 {
		res = res.WithHeader("Retry-After", strconv.Itoa(s.RetryAfterSeconds))
	}
	return res
}

func ipAllowed(clientIP string, allowed []string) bool {
	if len(allowed) == 0 || clientIP == "" {
		return false
	}
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return false
	}
	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if prefix, err := netip.ParsePrefix(entry); err == nil && prefix.Contains(addr) {
			return true
		}
		if target, err := netip.ParseAddr(entry); err == nil && target == addr {
			return true
		}
	}
	return false
}
