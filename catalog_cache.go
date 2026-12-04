package tenantcore

import (
	"context"
	"sync"
	"time"

	"go.laravel.com/cache"
)

// catalogCache caches central tenant and host lookups for Config.CacheTTL.
//
// With Config.CacheStore empty the cache lives in this process only, so a
// tenant suspended or deleted through another server keeps resolving here
// until its entry expires. Set Config.CacheStore to a shared Laravel cache
// store (such as "redis" or "database") to make invalidation visible to every
// server at once.
//
// When ttl <= 0 every operation is a no-op and lookups read the central
// database directly.
type catalogCache struct {
	ttl   time.Duration
	store string

	mu      sync.RWMutex
	tenants map[string]cachedTenant
	domains map[string]cachedDomain
	puts    int
}

type cachedTenant struct {
	tenant    Tenant
	expiresAt time.Time
}

type cachedDomain struct {
	domain    Domain
	expiresAt time.Time
}

const cacheKeyPrefix = "tenant-core:"

func newCatalogCache(ttl time.Duration, store string) *catalogCache {
	return &catalogCache{
		ttl:     ttl,
		store:   store,
		tenants: make(map[string]cachedTenant),
		domains: make(map[string]cachedDomain),
	}
}

func (c *catalogCache) enabled() bool {
	return c != nil && c.ttl > 0
}

// shared returns the configured Laravel cache store, or nil for the local
// in-process cache (or when ctx carries no application).
func (c *catalogCache) shared(ctx context.Context) *cache.Cache {
	if c.store == "" || !hasApplication(ctx) {
		return nil
	}
	return cache.Named(ctx, c.store)
}

func (c *catalogCache) getTenant(ctx context.Context, id string) (Tenant, bool) {
	if !c.enabled() {
		return Tenant{}, false
	}
	if store := c.shared(ctx); store != nil {
		t, ok, err := store.Get[Tenant](ctx, cacheKeyPrefix+"tenant:"+id)
		if err != nil || !ok {
			return Tenant{}, false
		}
		return t, true
	}

	c.mu.RLock()
	entry, ok := c.tenants[id]
	c.mu.RUnlock()
	if !ok || !time.Now().Before(entry.expiresAt) {
		return Tenant{}, false
	}
	return entry.tenant.Clone(), true
}

func (c *catalogCache) putTenant(ctx context.Context, t Tenant) {
	if !c.enabled() {
		return
	}
	if store := c.shared(ctx); store != nil {
		_ = store.Put(ctx, cacheKeyPrefix+"tenant:"+t.ID, t, c.ttl)
		return
	}

	c.mu.Lock()
	c.tenants[t.ID] = cachedTenant{tenant: t.Clone(), expiresAt: time.Now().Add(c.ttl)}
	c.sweepLocked()
	c.mu.Unlock()
}

// getHostResolution returns the cached tenant and domain for host. A host
// resolves only while its tenant entry is cached too, so invalidating a tenant
// also invalidates every host that points at it.
func (c *catalogCache) getHostResolution(ctx context.Context, host string) (Tenant, Domain, bool) {
	if !c.enabled() {
		return Tenant{}, Domain{}, false
	}
	if store := c.shared(ctx); store != nil {
		d, ok, err := store.Get[Domain](ctx, cacheKeyPrefix+"host:"+host)
		if err != nil || !ok {
			return Tenant{}, Domain{}, false
		}
		t, ok := c.getTenant(ctx, d.TenantID)
		if !ok {
			return Tenant{}, Domain{}, false
		}
		return t, d, true
	}

	nowAt := time.Now()
	c.mu.RLock()
	domainEntry, ok := c.domains[host]
	if !ok || !nowAt.Before(domainEntry.expiresAt) {
		c.mu.RUnlock()
		return Tenant{}, Domain{}, false
	}
	tenantEntry, ok := c.tenants[domainEntry.domain.TenantID]
	c.mu.RUnlock()

	if !ok || !nowAt.Before(tenantEntry.expiresAt) {
		return Tenant{}, Domain{}, false
	}
	return tenantEntry.tenant.Clone(), domainEntry.domain, true
}

func (c *catalogCache) putHostResolution(ctx context.Context, host string, t Tenant, d Domain) {
	if !c.enabled() {
		return
	}
	if store := c.shared(ctx); store != nil {
		_ = store.Put(ctx, cacheKeyPrefix+"host:"+host, d, c.ttl)
		c.putTenant(ctx, t)
		return
	}

	expiresAt := time.Now().Add(c.ttl)
	c.mu.Lock()
	c.domains[host] = cachedDomain{domain: d, expiresAt: expiresAt}
	c.tenants[t.ID] = cachedTenant{tenant: t.Clone(), expiresAt: expiresAt}
	c.sweepLocked()
	c.mu.Unlock()
}

// invalidate removes tenants and hosts from the cache. Callers run it after
// the central transaction commits (see Manager.invalidate) so a concurrent
// read cannot re-cache a row that is about to change.
func (c *catalogCache) invalidate(ctx context.Context, tenantIDs []string, hosts []string) {
	if !c.enabled() {
		return
	}
	if store := c.shared(ctx); store != nil {
		for _, id := range tenantIDs {
			_ = store.Forget(ctx, cacheKeyPrefix+"tenant:"+id)
		}
		for _, host := range hosts {
			_ = store.Forget(ctx, cacheKeyPrefix+"host:"+host)
		}
	}

	c.mu.Lock()
	for _, id := range tenantIDs {
		delete(c.tenants, id)
		for host, entry := range c.domains {
			if entry.domain.TenantID == id {
				delete(c.domains, host)
			}
		}
	}
	for _, host := range hosts {
		delete(c.domains, host)
	}
	c.mu.Unlock()
}

func (c *catalogCache) clear() {
	if !c.enabled() {
		return
	}
	c.mu.Lock()
	clear(c.tenants)
	clear(c.domains)
	c.mu.Unlock()
}

// sweepLocked drops expired local entries every 256 writes so the maps do not
// grow without bound. The caller holds c.mu.
func (c *catalogCache) sweepLocked() {
	c.puts++
	if c.puts%256 != 0 {
		return
	}
	nowAt := time.Now()
	for id, entry := range c.tenants {
		if !nowAt.Before(entry.expiresAt) {
			delete(c.tenants, id)
		}
	}
	for host, entry := range c.domains {
		if !nowAt.Before(entry.expiresAt) {
			delete(c.domains, host)
		}
	}
}
