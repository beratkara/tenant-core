// Package pool keeps a bounded set of tenant connection pools, reference
// counted so a pool in use is never closed, and evicts the least recently used
// idle pool when the limit is reached.
package pool

import (
	"context"
	"errors"
	"sync"

	"go.laravel.com/db"
)

// Stats reports live connection pool cache metrics for observability and
// health checks.
type Stats struct {
	// Open is the total number of tenant pools currently held in the cache.
	Open int `json:"open"`

	// Active is the number of cached pools currently serving in-flight work.
	Active int `json:"active"`

	// Idle is the number of cached pools with zero active users.
	Idle int `json:"idle"`

	// MaxPools is the configured upper bound on open pools in this process.
	MaxPools int `json:"max_pools"`

	// Acquires is the cumulative count of successful pool acquisitions.
	Acquires uint64 `json:"acquires"`

	// Evictions is the cumulative count of idle pools evicted due to capacity pressure.
	Evictions uint64 `json:"evictions"`
}

// Cache manages a bounded set of tenant *db.DB connection pools using
// reference counting and LRU eviction of idle pools.
type Cache struct {
	busy      error
	closedErr error
	mu        sync.Mutex
	entries   map[string]*entry
	limit     int
	clock     uint64
	acquires  uint64
	evictions uint64
	closed    bool
}

type entry struct {
	conn     *db.DB
	opening  chan struct{}
	users    int
	lastUsed uint64
	retired  bool
}

// New returns a Cache holding at most limit pools. Acquire returns busy when
// every pool is in use, and closed after Close.
func New(limit int, busy, closed error) *Cache {
	return &Cache{
		entries:   make(map[string]*entry),
		limit:     limit,
		busy:      busy,
		closedErr: closed,
	}
}

// Acquire obtains an open *db.DB pool for tenantID, opening it via openFn if
// not yet cached. Opening happens outside the mutex so slow credential lookups
// for one tenant never stall other tenants.
func (p *Cache) Acquire(
	ctx context.Context,
	tenantID string,
	openFn func() (*db.DB, error),
) (*db.DB, func(), error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, nil, p.closedErr
		}

		if existing := p.entries[tenantID]; existing != nil {
			if ready := existing.opening; ready != nil {
				p.mu.Unlock()
				select {
				case <-ready:
					continue
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
			}

			existing.users++
			p.acquires++
			p.mu.Unlock()
			return existing.conn, func() { p.release(tenantID, existing) }, nil
		}

		evictedConn, err := p.evictOldestIdleLocked()
		if err != nil {
			p.mu.Unlock()
			return nil, nil, err
		}

		reserved := &entry{
			opening: make(chan struct{}),
			users:   1,
		}
		p.entries[tenantID] = reserved
		p.mu.Unlock()

		if evictedConn != nil {
			_ = evictedConn.Close()
		}

		conn, err := p.completeOpen(tenantID, reserved, openFn)
		if err != nil {
			return nil, nil, err
		}

		return conn, func() { p.release(tenantID, reserved) }, nil
	}
}

// evictOldestIdleLocked makes room for a new pool when the cache is at capacity.
// Caller must hold p.mu; the returned *db.DB must be closed outside the lock.
func (p *Cache) evictOldestIdleLocked() (*db.DB, error) {
	if len(p.entries) < p.limit {
		return nil, nil
	}

	var oldestKey string
	var oldestEntry *entry

	for id, entry := range p.entries {
		if entry.users > 0 || entry.opening != nil {
			continue
		}
		if oldestEntry == nil || entry.lastUsed < oldestEntry.lastUsed {
			oldestKey = id
			oldestEntry = entry
		}
	}

	if oldestEntry == nil {
		return nil, p.busy
	}

	delete(p.entries, oldestKey)
	p.evictions++
	return oldestEntry.conn, nil
}

// completeOpen runs openFn and publishes the resulting connection (or cleans up
// the reservation if openFn returns an error or panics), waking any goroutines
// waiting on entry.opening.
func (p *Cache) completeOpen(
	tenantID string,
	entry *entry,
	openFn func() (*db.DB, error),
) (conn *db.DB, err error) {
	defer func() {
		p.mu.Lock()
		if conn == nil {
			if p.entries[tenantID] == entry {
				delete(p.entries, tenantID)
			}
		} else {
			p.acquires++
		}
		entry.conn = conn
		close(entry.opening)
		entry.opening = nil
		p.mu.Unlock()
	}()

	return openFn()
}

// release decrements the active user count for entry and closes its connection
// if the manager is closed or the entry was explicitly evicted while in use.
func (p *Cache) release(tenantID string, entry *entry) {
	p.mu.Lock()
	entry.users--
	p.clock++
	entry.lastUsed = p.clock

	shouldClose := (p.closed || entry.retired) && entry.users == 0
	if shouldClose && p.entries[tenantID] == entry {
		delete(p.entries, tenantID)
	}
	p.mu.Unlock()

	if shouldClose && entry.conn != nil {
		_ = entry.conn.Close()
	}
}

// Evict removes a single tenant's pool from the cache. If the pool is currently
// idle, it closes immediately; if in-flight requests are using it, it is marked
// retired and closed automatically when the last request finishes.
func (p *Cache) Evict(tenantID string) error {
	p.mu.Lock()
	entry := p.entries[tenantID]
	if entry == nil {
		p.mu.Unlock()
		return nil
	}

	delete(p.entries, tenantID)
	entry.retired = true
	idleConn := (*db.DB)(nil)
	if entry.users == 0 && entry.opening == nil {
		idleConn = entry.conn
	}
	p.mu.Unlock()

	if idleConn != nil {
		return idleConn.Close()
	}
	return nil
}

// Stats returns a point-in-time snapshot of pool usage.
func (p *Cache) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()

	stats := Stats{
		Open:      len(p.entries),
		MaxPools:  p.limit,
		Acquires:  p.acquires,
		Evictions: p.evictions,
	}
	for _, entry := range p.entries {
		if entry.users > 0 || entry.opening != nil {
			stats.Active++
		} else {
			stats.Idle++
		}
	}
	return stats
}

// Close retires all pools. Idle pools close immediately; active pools close as
// soon as their in-flight work completes.
func (p *Cache) Close() error {
	p.mu.Lock()
	p.closed = true

	var idleConns []*db.DB
	for id, entry := range p.entries {
		entry.retired = true
		if entry.users == 0 && entry.opening == nil && entry.conn != nil {
			idleConns = append(idleConns, entry.conn)
			delete(p.entries, id)
		}
	}
	p.mu.Unlock()

	var errs []error
	for _, conn := range idleConns {
		errs = append(errs, conn.Close())
	}
	return errors.Join(errs...)
}
