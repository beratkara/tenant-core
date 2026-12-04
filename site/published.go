package site

import (
	"cmp"
	"errors"
	"net/http"
	"strings"

	tenantcore "github.com/beratkara/tenant-core"
	"go.laravel.com/web"
)

// Published is route middleware for a tenant's public site:
//
//   - a host that is not a verified domain answers 404 Not Found;
//
//   - a host that belongs to another tenant than the identified one answers
//     404 Not Found;
//
//   - a GET or HEAD on a secondary verified domain is redirected with 301 to
//     the primary domain, keeping the path and query.
//
//     route.Middleware(tenancy.IdentifyByDomain(), site.Published{})
type Published struct {
	// Scheme of redirect targets. Empty means "https".
	Scheme string
	// NoCanonicalRedirect serves secondary domains instead of redirecting.
	NoCanonicalRedirect bool
}

// Handle implements web.Middleware.
func (p Published) Handle(r *web.Request, next web.Next) *web.Response {
	tenancy := tenantcore.From(r)
	current, ok := tenantcore.CurrentDomain(r)
	if !ok {
		host, err := tenantcore.NormalizeHost(r.Host)
		if err != nil {
			return web.Abort(http.StatusNotFound)
		}
		found, err := tenancy.FindDomain(r, host)
		if errors.Is(err, tenantcore.ErrDomainNotFound) {
			return web.Abort(http.StatusNotFound)
		}
		if err != nil {
			return web.Fail(err)
		}
		current = found
	}

	if id, inTenant := tenantcore.Current(r); inTenant && current.TenantID != id {
		return web.Abort(http.StatusNotFound)
	}
	if !current.IsVerified() {
		return web.Abort(http.StatusNotFound)
	}

	cacheable := r.Method == http.MethodGet || r.Method == http.MethodHead
	if p.NoCanonicalRedirect || current.IsPrimary || !cacheable {
		return next(r)
	}
	primary, err := tenancy.PrimaryDomain(r, current.TenantID)
	if err != nil && !errors.Is(err, tenantcore.ErrDomainNotFound) {
		r.Report(err)
	}
	if err != nil || primary.Host == "" || primary.Host == current.Host {
		return next(r)
	}

	uri := r.URL.RequestURI()
	if !strings.HasPrefix(uri, "/") {
		uri = "/" + uri
	}
	scheme := cmp.Or(strings.TrimSpace(p.Scheme), "https")
	return web.Redirect(scheme + "://" + primary.Host + uri).WithStatus(http.StatusMovedPermanently)
}
