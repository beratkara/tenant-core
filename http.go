package tenantcore

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/middleware"
	"go.laravel.com/storage"
	"go.laravel.com/web"
)

func (m *Manager) installMiddleware(stack *laravel.Middleware) {
	if !m.config.DisableGlobalIdentify {
		stack.Global.Append(GlobalIdentify{manager: m})
	}

	for i, item := range stack.Web {
		var centralSession middleware.StartSession
		switch v := item.(type) {
		case middleware.StartSession:
			centralSession = v
		case *middleware.StartSession:
			centralSession = *v
		default:
			continue
		}
		stack.Web[i] = TenantSessions{manager: m, central: centralSession}
		break
	}
}

// GlobalIdentify is the global middleware Register installs (unless
// Config.DisableGlobalIdentify is set): it enters the tenant owning the
// request's host and lets central hosts through. An application removes it
// with
//
//	m.Global.Remove(tenantcore.GlobalIdentify{})
type GlobalIdentify struct{ manager *Manager }

// Handle implements web.Middleware.
func (g GlobalIdentify) Handle(r *web.Request, next web.Next) *web.Response {
	m := g.manager
	if m == nil {
		m = From(r)
	}
	return m.identifyGlobal(r, next)
}

// TenantSessions replaces the application's StartSession in the web stack: a
// central request keeps the application's session store, a tenant request
// gets one in the tenant's own database.
type TenantSessions struct {
	manager *Manager
	central middleware.StartSession
}

// Handle implements web.Middleware.
func (s TenantSessions) Handle(r *web.Request, next web.Next) *web.Response {
	if IsCentral(r) {
		return s.central.Handle(r, next)
	}

	m := s.manager
	if m == nil {
		m = From(r)
	}
	iso, err := m.activeIsolator()
	if err != nil {
		return web.Fail(err)
	}

	tenantSession := middleware.StartSession{
		Store: iso.sessionStore(r),
	}
	return tenantSession.Handle(r, next)
}

func (m *Manager) identifyGlobal(r *web.Request, next web.Next) *web.Response {
	host, err := NormalizeHost(r.Host)
	if err != nil {
		return web.Abort(http.StatusBadRequest)
	}

	// Central hosts bypass host identification. Config.CentralResolve may
	// still enter a tenant here (for example from an X-Tenant header), which
	// is the only way a web route on a central host gets the tenant's session,
	// CSRF token, and authenticated user: route-group middleware such as
	// IdentifyByRequestData runs after StartSession and auth have already used
	// the central database.
	if m.centralHosts[host] {
		resolve := m.config.CentralResolve
		if resolve == nil {
			return next(r)
		}
		id, err := resolve(r)
		if errors.Is(err, ErrNotFound) {
			return next(r)
		}
		if err != nil {
			return translateHTTPError(err)
		}
		tenant, err := m.Find(r, id)
		if err != nil {
			return translateHTTPError(err)
		}
		return m.serveInTenant(r, next, tenant, Domain{}, false, nil)
	}

	tenant, resolvedDomain, hasDomain, err := m.resolveGlobalTenant(r, host)
	if err != nil {
		return translateHTTPError(err)
	}

	return m.serveInTenant(r, next, tenant, resolvedDomain, hasDomain, nil)
}

func (m *Manager) resolveGlobalTenant(r *web.Request, normalizedHost string) (Tenant, Domain, bool, error) {
	if resolve := m.config.Resolve; resolve != nil {
		id, err := resolve(r)
		if err != nil {
			return Tenant{}, Domain{}, false, err
		}
		tenant, err := m.Find(r, id)
		return tenant, Domain{}, false, err
	}

	tenant, domain, err := m.findTenantAndDomainByHost(r, normalizedHost)
	return tenant, domain, err == nil, err
}

func (m *Manager) serveInTenant(
	r *web.Request,
	next web.Next,
	tenant Tenant,
	domain Domain,
	hasDomain bool,
	onFail func(*web.Request, error) *web.Response,
) *web.Response {
	tenantCtx, release, err := m.acquireTenant(r, tenant)
	if err != nil {
		if onFail != nil {
			return onFail(r, err)
		}
		return translateHTTPError(err)
	}
	// Keep the connection lease and bootstrappers alive until the response
	// has been written: streamed responses, r.Background work, and OnFinish
	// callbacks run after the handler returns.
	laravel.OnFinish(r, func(context.Context) error { release(); return nil })

	if hasDomain {
		tenantCtx = withResolvedDomain(tenantCtx, domain)
	}
	return next(r.WithContext(tenantCtx))
}

func translateHTTPError(err error) *web.Response {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrDomainNotFound), errors.Is(err, ErrUnverifiedDomain):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, ErrSuspended), errors.Is(err, ErrMembershipDenied), errors.Is(err, ErrCrossTenant):
		return web.Abort(http.StatusForbidden)
	case errors.Is(err, ErrPending), errors.Is(err, ErrPoolBusy), errors.Is(err, ErrClosed):
		return web.Abort(http.StatusServiceUnavailable)
	default:
		return web.Fail(err)
	}
}

// =============================================================================
// Route-Level Identification Middlewares (Works on CentralHosts too!)
// =============================================================================

// IdentifyByRequestData returns a route-group middleware that initializes
// tenancy from a configurable header (default "X-Tenant"), query parameter
// (default "tenant"), or cookie — even when the request arrives on a CentralHost
// such as "app.example.com" or "localhost".
//
// HTTP OPTIONS preflight requests pass through untouched by default.
func (m *Manager) IdentifyByRequestData(opts ...RequestDataOptions) web.Middleware {
	cfg := normalizeRequestDataOptions(opts...)
	resolver := RequestDataResolver(cfg)

	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if !cfg.DisableSkipOptions && r.Method == http.MethodOptions {
			return next(r)
		}
		if IsTenant(r) {
			return next(r)
		}

		id, err := resolver(r)
		if err != nil {
			if cfg.OnFail != nil {
				return cfg.OnFail(r, err)
			}
			return translateHTTPError(err)
		}

		tenant, err := m.Find(r, id)
		if err != nil {
			if cfg.OnFail != nil {
				return cfg.OnFail(r, err)
			}
			return translateHTTPError(err)
		}

		return m.serveInTenant(r, next, tenant, Domain{}, false, cfg.OnFail)
	})
}

// IdentifyByHeader is a shorthand route middleware for IdentifyByRequestData
// using a single header name (such as "X-Tenant" or "X-Tenant-ID") with query
// parameter fallback disabled.
func (m *Manager) IdentifyByHeader(headerName string) web.Middleware {
	return m.IdentifyByRequestData(RequestDataOptions{
		Header:            cmp.Or(strings.TrimSpace(headerName), DefaultRequestHeader),
		DisableQueryParam: true,
	})
}

// IdentifyByDomain returns a route middleware that resolves tenancy from the
// request's Host header via tenant_core_domains and populates [CurrentDomain].
func (m *Manager) IdentifyByDomain() web.Middleware {
	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if IsTenant(r) {
			return next(r)
		}
		host, err := NormalizeHost(r.Host)
		if err != nil {
			return web.Abort(http.StatusBadRequest)
		}
		if m.centralHosts[host] {
			return web.Abort(http.StatusNotFound)
		}

		tenant, domain, err := m.findTenantAndDomainByHost(r, host)
		if err != nil {
			return translateHTTPError(err)
		}
		return m.serveInTenant(r, next, tenant, domain, true, nil)
	})
}

// IdentifyBySubdomain returns a route middleware that resolves tenancy from the
// leftmost subdomain label under baseDomains.
func (m *Manager) IdentifyBySubdomain(baseDomains ...string) web.Middleware {
	return m.IdentifyBy(SubdomainResolver(baseDomains...))
}

// IdentifyByDomainOrSubdomain resolves subdomain requests under baseDomains by
// their subdomain ID and all other hosts via tenant_core_domains.
func (m *Manager) IdentifyByDomainOrSubdomain(baseDomains ...string) web.Middleware {
	sub := SubdomainResolver(baseDomains...)

	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if IsTenant(r) {
			return next(r)
		}
		if id, err := sub(r); err == nil {
			tenant, findErr := m.Find(r, id)
			if findErr != nil {
				return translateHTTPError(findErr)
			}
			return m.serveInTenant(r, next, tenant, Domain{}, false, nil)
		}
		return m.IdentifyByDomain().Handle(r, next)
	})
}

// IdentifyByPath returns a route middleware that resolves tenancy from a URL
// path segment index.
func (m *Manager) IdentifyByPath(segmentIndex int) web.Middleware {
	return m.IdentifyBy(PathPrefixResolver(segmentIndex))
}

// IdentifyBy returns a route middleware that enters the tenant returned by resolver.
func (m *Manager) IdentifyBy(resolver Resolver) web.Middleware {
	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if IsTenant(r) {
			return next(r)
		}
		id, err := resolver(r)
		if err != nil {
			return translateHTTPError(err)
		}
		tenant, err := m.Find(r, id)
		if err != nil {
			return translateHTTPError(err)
		}
		return m.serveInTenant(r, next, tenant, Domain{}, false, nil)
	})
}

// UniversalIdentify attempts to resolve and enter a tenant via resolver, but if
// no tenant matches (ErrNotFound), continues serving the request in the central
// context instead of aborting with 404 (mirroring Stancl's UniversalRoutes).
func (m *Manager) UniversalIdentify(resolver Resolver) web.Middleware {
	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if IsTenant(r) || resolver == nil {
			return next(r)
		}
		id, err := resolver(r)
		if errors.Is(err, ErrNotFound) {
			return next(r)
		}
		if err != nil {
			return translateHTTPError(err)
		}
		tenant, err := m.Find(r, id)
		if errors.Is(err, ErrNotFound) {
			return next(r)
		}
		if err != nil {
			return translateHTTPError(err)
		}
		return m.serveInTenant(r, next, tenant, Domain{}, false, nil)
	})
}

// =============================================================================
// Route Guards: Central/Tenant, Membership, Published Domain, Maintenance, Session
// =============================================================================

// TenantOnly restricts a route group to requests inside an active tenant
// scope, answering 404 Not Found otherwise.
//
//	router.Middleware(tenantcore.TenantOnly{})
type TenantOnly struct{}

// Handle implements web.Middleware.
func (TenantOnly) Handle(r *web.Request, next web.Next) *web.Response {
	if IsCentral(r) {
		return web.Abort(http.StatusNotFound)
	}
	return next(r)
}

// PreventAccessFromCentralDomains is [TenantOnly] under Stancl Tenancy's
// name.
type PreventAccessFromCentralDomains = TenantOnly

// CentralOnly restricts a route group to central requests outside any
// tenant, answering 404 Not Found otherwise.
type CentralOnly struct{}

// Handle implements web.Middleware.
func (CentralOnly) Handle(r *web.Request, next web.Next) *web.Response {
	if IsTenant(r) {
		return web.Abort(http.StatusNotFound)
	}
	return next(r)
}

// MembershipCheck reports whether the caller of r is allowed to access tenant
// (for example, checking a central tenant_user pivot or platform-admin role).
type MembershipCheck func(r *web.Request, tenant Tenant) (allowed bool, err error)

// EnsureMember verifies that the authenticated request user actually belongs to
// the active tenant before any tenant handler executes, such as on X-Tenant
// API routes.
func (m *Manager) EnsureMember(check MembershipCheck) web.Middleware {
	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if r.Method == http.MethodOptions {
			return next(r)
		}
		if check == nil {
			return web.Fail(errors.New("tenant-core: EnsureMember requires a MembershipCheck"))
		}
		tenant, ok := CurrentTenant(r)
		if !ok {
			return web.Abort(http.StatusForbidden)
		}

		// Run membership check against central context by default so central
		// user/pivot queries work seamlessly regardless of isolation mode.
		allowed, err := check(r.WithContext(Central(r)), tenant)
		if err != nil {
			return web.Fail(err)
		}
		if !allowed {
			return web.Abort(http.StatusForbidden)
		}
		return next(r)
	})
}

// requestPathAndQuery returns the request's path and query in their original
// escaped form (so %2F and spaces survive a redirect).
func requestPathAndQuery(r *web.Request) string {
	uri := r.URL.RequestURI()
	if !strings.HasPrefix(uri, "/") {
		uri = "/" + uri
	}
	return uri
}

// ScopeSessions stamps `_tenant_id` into the active HTTP session and aborts
// with 403 Forbidden if a session created under one tenant is presented to a
// different tenant (mirroring Stancl's ScopeSessions middleware).
type ScopeSessions struct{}

// Handle implements web.Middleware.
func (ScopeSessions) Handle(r *web.Request, next web.Next) *web.Response {
	tenantID, ok := Current(r)
	if !ok {
		return web.Abort(http.StatusForbidden)
	}
	if !r.HasSession() {
		return next(r)
	}

	const sessionKey = "_tenant_id"
	sess := r.Session()
	existing, hasExisting := sess.Get(sessionKey).(string)
	if !hasExisting || existing == "" {
		sess.Put(sessionKey, tenantID)
		return next(r)
	}
	if existing != tenantID {
		return web.Abort(http.StatusForbidden)
	}
	return next(r)
}

// CrossDomainRedirect builds an HTTP redirect response to another tenant or
// central domain while preserving or replacing the target path (
// Stancl's CrossDomainRedirect feature).
func CrossDomainRedirect(r *web.Request, targetDomain string, pathAndQuery string, status ...int) *web.Response {
	host, err := NormalizeHost(targetDomain)
	if err != nil {
		return web.Fail(err)
	}

	scheme := "http"
	if r != nil && r.IsSecure() {
		scheme = "https"
	}
	if pathAndQuery == "" && r != nil {
		pathAndQuery = requestPathAndQuery(r)
	}
	if !strings.HasPrefix(pathAndQuery, "/") {
		pathAndQuery = "/" + pathAndQuery
	}

	code := http.StatusFound
	if len(status) > 0 && status[0] >= 300 && status[0] < 400 {
		code = status[0]
	}
	return web.Redirect(scheme + "://" + host + pathAndQuery).WithStatus(code)
}

// ServeTenantAsset returns a handler that safely serves files belonging to the
// active tenant under "tenants/<tenantID>/<subDir>/<pathParam>" from a Laravel
// storage disk (or default disk when diskName is empty), returning 404 on
// missing files or path traversal attempts (mirroring Stancl's TenantAssetsController).
func ServeTenantAsset(diskName string, subDir string, pathParam string) web.Handler {
	param := cmp.Or(pathParam, "path")

	return func(r *web.Request) *web.Response {
		rawPath := r.PathValue(param)
		if strings.TrimSpace(rawPath) == "" || strings.Contains(rawPath, "..") {
			return web.Abort(http.StatusNotFound)
		}

		var parts []string
		if strings.TrimSpace(subDir) != "" {
			parts = append(parts, subDir)
		}
		parts = append(parts, rawPath)

		scopedPath, err := StoragePath(r, parts...)
		if err != nil {
			return web.Abort(http.StatusNotFound)
		}

		var disk *storage.Disk
		if diskName != "" {
			disk = storage.Use(diskName)
		} else {
			disk = storage.From(r)
		}

		// DiskFile answers 404 for a missing file itself; checking Exists first
		// would only add a race and turn storage faults into 404s.
		return web.DiskFile(disk, scopedPath)
	}
}
