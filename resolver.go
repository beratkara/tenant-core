package tenantcore

import (
	"cmp"
	"errors"
	"strings"

	"go.laravel.com/web"
)

// DefaultRequestHeader and DefaultRequestQueryParam match Stancl Tenancy's
// InitializeTenancyByRequestData defaults ("X-Tenant" and "tenant"), while
// remaining fully customizable per route group or Resolver.
const (
	DefaultRequestHeader     = "X-Tenant"
	DefaultRequestQueryParam = "tenant"
)

// Resolver extracts a tenant catalogue ID from an incoming HTTP request.
// Return [ErrNotFound] when the request does not match a tenant.
type Resolver func(r *web.Request) (string, error)

// RequestDataOptions customizes how [RequestDataResolver] and
// [Manager.IdentifyByRequestData] read the tenant identifier from HTTP requests
// (modeled after Stancl's `InitializeTenancyByRequestData`).
type RequestDataOptions struct {
	// Header names the HTTP request header carrying the tenant ID (such as
	// "X-Tenant", "X-Tenant-ID", or "X-Organization").
	// When RequestDataOptions is zero-valued, defaults to "X-Tenant".
	// Set DisableHeader: true to ignore headers completely.
	Header        string
	DisableHeader bool

	// QueryParam names the URL query parameter fallback when Header is absent
	// (such as "tenant"). Defaults to "tenant" unless DisableQueryParam is true.
	QueryParam        string
	DisableQueryParam bool

	// Cookie optionally names a fallback HTTP cookie carrying the tenant ID.
	Cookie string

	// DisableSkipOptions forces tenancy resolution even on HTTP OPTIONS
	// preflight requests. By default (false), OPTIONS preflight requests pass
	// through untouched so browser CORS preflights succeed.
	DisableSkipOptions bool

	// OnFail optionally overrides the HTTP response returned when tenant
	// identification fails on this route group.
	OnFail func(r *web.Request, err error) *web.Response
}

func normalizeRequestDataOptions(opts ...RequestDataOptions) RequestDataOptions {
	var cfg RequestDataOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	if !cfg.DisableHeader && strings.TrimSpace(cfg.Header) == "" {
		cfg.Header = DefaultRequestHeader
	}
	if !cfg.DisableQueryParam && strings.TrimSpace(cfg.QueryParam) == "" {
		cfg.QueryParam = DefaultRequestQueryParam
	}
	return cfg
}

// RequestDataResolver extracts the tenant ID from a configurable HTTP header
// (default "X-Tenant"), falling back to a configurable query parameter (default
// "tenant") and optional cookie.
func RequestDataResolver(opts ...RequestDataOptions) Resolver {
	cfg := normalizeRequestDataOptions(opts...)

	return func(r *web.Request) (string, error) {
		var raw string
		if !cfg.DisableHeader && cfg.Header != "" {
			raw = strings.TrimSpace(r.Header.Get(cfg.Header))
		}
		if raw == "" && !cfg.DisableQueryParam && cfg.QueryParam != "" {
			raw = strings.TrimSpace(r.URL.Query().Get(cfg.QueryParam))
		}
		if raw == "" && cfg.Cookie != "" {
			raw = strings.TrimSpace(r.CookieValue(cfg.Cookie))
		}
		if raw == "" {
			return "", ErrNotFound
		}
		if err := ValidateID(raw); err != nil {
			return "", ErrNotFound
		}
		return raw, nil
	}
}

// DomainResolver resolves tenants by matching the request's normalized Host
// header against registered entries in the central tenant_core_domains table.
func DomainResolver(manager *Manager) Resolver {
	return func(r *web.Request) (string, error) {
		tenant, err := manager.FindByDomain(r, r.Host)
		if err != nil {
			return "", err
		}
		return tenant.ID, nil
	}
}

// SubdomainResolver extracts the single leftmost subdomain label from requests
// matching any of baseDomains. For example, with baseDomain "app.example.com",
// a request to "acme.app.example.com" resolves to tenant ID "acme".
func SubdomainResolver(baseDomains ...string) Resolver {
	normalizedBases := make([]string, 0, len(baseDomains))
	for _, raw := range baseDomains {
		if host, err := NormalizeHost(raw); err == nil {
			normalizedBases = append(normalizedBases, host)
		}
	}

	return func(r *web.Request) (string, error) {
		host, err := NormalizeHost(r.Host)
		if err != nil {
			return "", ErrNotFound
		}

		for _, base := range normalizedBases {
			suffix := "." + base
			if !strings.HasSuffix(host, suffix) {
				continue
			}
			sub := strings.TrimSuffix(host, suffix)
			if sub == "" || strings.Contains(sub, ".") {
				continue
			}
			if err := ValidateID(sub); err != nil {
				return "", ErrNotFound
			}
			return sub, nil
		}

		return "", ErrNotFound
	}
}

// DomainOrSubdomainResolver resolves subdomain requests under baseDomains by
// their subdomain ID and all other hosts by exact lookup in tenant_core_domains
// (mirroring Stancl's InitializeTenancyByDomainOrSubdomain).
func DomainOrSubdomainResolver(manager *Manager, baseDomains ...string) Resolver {
	subResolver := SubdomainResolver(baseDomains...)
	domResolver := DomainResolver(manager)

	return func(r *web.Request) (string, error) {
		if id, err := subResolver(r); err == nil {
			return id, nil
		}
		return domResolver(r)
	}
}

// HeaderResolver resolves the tenant ID strictly from a single HTTP request
// header (defaulting to "X-Tenant" when headerName is empty).
func HeaderResolver(headerName string) Resolver {
	header := cmp.Or(strings.TrimSpace(headerName), DefaultRequestHeader)

	return func(r *web.Request) (string, error) {
		value := strings.TrimSpace(r.Header.Get(header))
		if value == "" {
			return "", ErrNotFound
		}
		if err := ValidateID(value); err != nil {
			return "", ErrNotFound
		}
		return value, nil
	}
}

// PathPrefixResolver extracts the tenant ID from a zero-based URL path segment.
func PathPrefixResolver(segmentIndex int) Resolver {
	return func(r *web.Request) (string, error) {
		if segmentIndex < 0 {
			return "", ErrNotFound
		}
		trimmed := strings.Trim(r.URL.Path, "/")
		if trimmed == "" {
			return "", ErrNotFound
		}

		segments := strings.Split(trimmed, "/")
		if segmentIndex >= len(segments) {
			return "", ErrNotFound
		}

		candidate := segments[segmentIndex]
		if err := ValidateID(candidate); err != nil {
			return "", ErrNotFound
		}
		return candidate, nil
	}
}

// QueryParamResolver reads the tenant ID from a URL query parameter (defaulting
// to "tenant" when paramName is empty).
func QueryParamResolver(paramName string) Resolver {
	param := cmp.Or(strings.TrimSpace(paramName), DefaultRequestQueryParam)

	return func(r *web.Request) (string, error) {
		value := strings.TrimSpace(r.URL.Query().Get(param))
		if value == "" {
			return "", ErrNotFound
		}
		if err := ValidateID(value); err != nil {
			return "", ErrNotFound
		}
		return value, nil
	}
}

// CookieResolver reads the tenant ID from an HTTP cookie.
func CookieResolver(cookieName string) Resolver {
	name := cmp.Or(strings.TrimSpace(cookieName), "tenant_id")

	return func(r *web.Request) (string, error) {
		value := strings.TrimSpace(r.CookieValue(name))
		if value == "" {
			return "", ErrNotFound
		}
		if err := ValidateID(value); err != nil {
			return "", ErrNotFound
		}
		return value, nil
	}
}

// ChainResolvers tries each resolver in order and returns the first resolved
// tenant ID. When a resolver returns ErrNotFound, ChainResolvers advances to
// the next resolver; any other error stops the chain immediately.
func ChainResolvers(resolvers ...Resolver) Resolver {
	return func(r *web.Request) (string, error) {
		for _, resolve := range resolvers {
			if resolve == nil {
				continue
			}
			id, err := resolve(r)
			if err == nil {
				return id, nil
			}
			if !errors.Is(err, ErrNotFound) {
				return "", err
			}
		}
		return "", ErrNotFound
	}
}
