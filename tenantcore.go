package tenantcore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/beratkara/tenant-core/migrations"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

// Manager coordinates tenant resolution, database isolation modes,
// bootstrappers, domain verification, modules, impersonation, and connection
// pool lifecycles for one Laravel application.
type Manager struct {
	configErr    error
	config       Config
	centralHosts map[string]bool
	cache        *catalogCache

	mu        sync.RWMutex
	appConfig *config.Config
	iso       isolator
}

// New constructs a Manager to install in laravel.Options.Packages.
func New(cfg Config) *Manager {
	cfg.Drivers = slices.Clone(cfg.Drivers)
	cfg.Migrations = slices.Clone(cfg.Migrations)
	cfg.CentralHosts = slices.Clone(cfg.CentralHosts)
	cfg.Bootstrappers = slices.Clone(cfg.Bootstrappers)
	cfg.Adapters = maps.Clone(cfg.Adapters)
	cfg.Seeders = slices.Clone(cfg.Seeders)

	if cfg.Isolation == nil && cfg.Database != nil {
		cfg.Isolation = SeparateDatabase{
			Database:       cfg.Database,
			CreateDatabase: cfg.CreateDatabase,
			MaxPools:       cfg.MaxPools,
		}
	}

	manager := &Manager{
		config:       cfg,
		centralHosts: make(map[string]bool, len(cfg.CentralHosts)),
		cache:        newCatalogCache(cfg.CacheTTL, cfg.CacheStore),
	}

	for _, rawHost := range cfg.CentralHosts {
		normalized, err := NormalizeHost(rawHost)
		if err != nil {
			manager.configErr = err
			break
		}
		manager.centralHosts[normalized] = true
	}

	if manager.configErr == nil && cfg.Isolation != nil {
		iso, err := cfg.Isolation.build(manager)
		if err != nil {
			manager.configErr = err
		} else {
			manager.iso = iso
		}
	}

	return manager
}

// Register installs central catalogue migrations, isolation migrations, HTTP
// middleware, structured log enrichment, and tenant CLI commands into the
// Laravel application.
func (m *Manager) Register(r *laravel.Registrar) error {
	if m.configErr != nil {
		return m.configErr
	}
	if m.config.Isolation == nil {
		return errors.New("tenant-core: configure Config.Isolation (SeparateDatabase, SeparateSchema, or SharedSchema)")
	}

	m.mu.Lock()
	m.appConfig = r.Config()
	if err := m.applyEnv(r.Env()); err != nil {
		m.mu.Unlock()
		return err
	}
	if m.iso == nil {
		iso, err := m.config.Isolation.build(m)
		if err != nil {
			m.mu.Unlock()
			return err
		}
		m.iso = iso
	}
	iso := m.iso
	m.mu.Unlock()

	if err := iso.validateWithApp(r.Config(), m.config.Drivers); err != nil {
		return err
	}

	r.Services(m)
	// Expected tenancy outcomes (unknown, pending, suspended, or maintenance
	// tenants) render with their own status but are not server faults.
	r.Errors(web.Errors{Ignore: expected})
	r.Migrations(migrations.All...)
	iso.registerMigrations(r, m.config.Migrations)
	r.Middleware(m.installMiddleware)
	r.Commands(m.commands()...)

	return nil
}

// From retrieves the Manager registered with the Laravel application in ctx.
func From(ctx context.Context) *Manager {
	return laravel.ServicesOf[*Manager](ctx)
}

// Mode returns the configured database isolation mode of this Manager.
func (m *Manager) Mode() IsolationMode {
	if m.config.Isolation == nil {
		return ""
	}
	return m.config.Isolation.Mode()
}

// InvalidateCache clears all entries from the in-memory central catalogue cache.
func (m *Manager) InvalidateCache() {
	m.cache.clear()
}

// EvictPool closes and removes a single tenant's connection pool from the cache.
func (m *Manager) EvictPool(tenantID string) error {
	iso, err := m.activeIsolator()
	if err != nil {
		return err
	}
	return iso.evictPool(tenantID)
}

// PoolStats returns live metrics for open, active, and idle tenant pools.
func (m *Manager) PoolStats() PoolStats {
	iso, err := m.activeIsolator()
	if err != nil {
		return PoolStats{}
	}
	return iso.poolStats()
}

// Close retires all open tenant connection pools. In-flight requests retain
// their pool until their callback returns.
func (m *Manager) Close() error {
	iso, err := m.activeIsolator()
	if err != nil {
		return nil
	}
	return iso.close()
}

// Run enters an active tenant's scope for the duration of work.
func (m *Manager) Run(ctx context.Context, id string, work func(context.Context) error) error {
	if activeID, ok := Current(ctx); ok && activeID == id {
		return work(ctx)
	}
	if db.InTransaction(ctx) {
		return ErrTransactionSwitch
	}

	tenant, err := m.Find(ctx, id)
	if err != nil {
		return err
	}
	return m.runTenant(ctx, tenant, work)
}

func (m *Manager) runTenant(ctx context.Context, tenant Tenant, work func(context.Context) error) error {
	tenantCtx, release, err := m.acquireTenant(ctx, tenant)
	if err != nil {
		return err
	}
	defer release()
	return work(tenantCtx)
}

// acquireTenant checks that tenant may serve work and enters its scope. The
// caller must call release once the work (including any streamed response)
// is finished.
func (m *Manager) acquireTenant(ctx context.Context, tenant Tenant) (context.Context, func(), error) {
	switch tenant.Status {
	case StatusPending:
		return nil, nil, ErrPending
	case StatusSuspended:
		return nil, nil, ErrSuspended
	case StatusActive:
		// Ready to serve.
	default:
		if !tenant.Ready {
			return nil, nil, ErrPending
		}
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return nil, nil, err
	}
	return iso.acquire(ctx, tenant)
}

// ForEach executes work sequentially inside every active tenant's context,
// ordered by tenant ID. Stops and returns on the first error.
func (m *Manager) ForEach(ctx context.Context, work func(ctx context.Context, tenant Tenant) error) error {
	return m.RunForMultiple(ctx, nil, work)
}

// RunForMultiple executes work sequentially inside the specified tenant IDs
// (or all active tenants when ids is empty), mirroring Stancl's
// tenancy()->runForMultiple(...).
func (m *Manager) RunForMultiple(ctx context.Context, ids []string, work func(ctx context.Context, tenant Tenant) error) error {
	if db.InTransaction(ctx) {
		return ErrTransactionSwitch
	}
	central := Central(ctx)
	var tenants []Tenant

	if len(ids) == 0 {
		var err error
		tenants, err = m.List(central, WithStatus(StatusActive))
		if err != nil {
			return err
		}
	} else {
		tenants = make([]Tenant, 0, len(ids))
		for _, id := range ids {
			t, err := m.Find(central, id)
			if err != nil {
				return err
			}
			tenants = append(tenants, t)
		}
	}

	for _, tenant := range tenants {
		if err := m.runTenant(central, tenant, func(tenantCtx context.Context) error {
			return work(tenantCtx, tenant)
		}); err != nil {
			return fmt.Errorf("tenant %q: %w", tenant.ID, err)
		}
	}
	return nil
}

// Migrate applies pending tenant migrations to a single active tenant.
func (m *Manager) Migrate(ctx context.Context, id string) (int, error) {
	if db.InTransaction(ctx) {
		return 0, ErrTransactionSwitch
	}

	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return 0, err
	}
	if tenant.IsPending() {
		return 0, ErrPending
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return 0, err
	}

	applied, err := iso.migrate(central, tenant)
	if err != nil {
		return applied, err
	}
	dispatchEvent(central, TenantMigrated{TenantID: id, Applied: applied})
	return applied, nil
}

// MigrateFresh drops all tables inside a single tenant's database or schema and
// re-runs all tenant migrations from scratch (unavailable in SharedSchema mode).
func (m *Manager) MigrateFresh(ctx context.Context, id string) (int, error) {
	if db.InTransaction(ctx) {
		return 0, ErrTransactionSwitch
	}

	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return 0, err
	}
	if tenant.IsPending() {
		return 0, ErrPending
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return 0, err
	}

	applied, err := iso.migrateFresh(central, tenant)
	if err != nil {
		return applied, err
	}
	dispatchEvent(central, TenantMigrated{TenantID: id, Applied: applied})
	return applied, nil
}

// MigrateAll applies pending migrations to every active tenant in ID order.
func (m *Manager) MigrateAll(ctx context.Context) (map[string]int, error) {
	tenants, err := m.List(ctx, WithStatus(StatusActive))
	if err != nil {
		return nil, err
	}

	results := make(map[string]int, len(tenants))
	for _, tenant := range tenants {
		applied, migErr := m.Migrate(ctx, tenant.ID)
		if migErr != nil {
			return results, fmt.Errorf("migrate tenant %q: %w", tenant.ID, migErr)
		}
		results[tenant.ID] = applied
	}
	return results, nil
}

// MigrationStatus returns the migration history and pending status for tenantID.
func (m *Manager) MigrationStatus(ctx context.Context, id string) ([]db.MigrationStatus, error) {
	if db.InTransaction(ctx) {
		return nil, ErrTransactionSwitch
	}
	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return nil, err
	}
	if tenant.IsPending() {
		return nil, ErrPending
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return nil, err
	}
	return iso.migrationStatus(central, tenant)
}

// Seed runs tenant seeders inside tenantID's context, the way `laravel
// db:seed` runs the application's: the named seeders (or every entry of
// Config.Seeders, in order, when names is empty) run once each inside one
// tenant database transaction, so a failing seeder rolls back the whole run.
func (m *Manager) Seed(ctx context.Context, id string, names ...string) error {
	if db.InTransaction(ctx) {
		return ErrTransactionSwitch
	}
	seeders, err := m.resolveSeeders(names...)
	if err != nil {
		return err
	}

	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return err
	}
	return m.seedTenant(central, tenant, seeders)
}

// SeedAll runs the named (or all) tenant seeders across every active tenant,
// each tenant in its own transaction. It stops at the first failing tenant.
func (m *Manager) SeedAll(ctx context.Context, names ...string) error {
	if db.InTransaction(ctx) {
		return ErrTransactionSwitch
	}
	seeders, err := m.resolveSeeders(names...)
	if err != nil {
		return err
	}
	central := Central(ctx)
	tenants, err := m.List(central, WithStatus(StatusActive))
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		if err := m.seedTenant(central, tenant, seeders); err != nil {
			return fmt.Errorf("tenant %q: %w", tenant.ID, err)
		}
	}
	return nil
}

func (m *Manager) seedTenant(central context.Context, tenant Tenant, seeders []Seeder) error {
	err := m.runTenant(central, tenant, func(tenantCtx context.Context) error {
		return db.Transaction(tenantCtx, func(tx context.Context) error {
			for _, seeder := range seeders {
				if err := seeder.Run(tx, tenant); err != nil {
					return fmt.Errorf("seeder %q: %w", seeder.Name, err)
				}
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	for _, seeder := range seeders {
		dispatchEvent(central, TenantSeeded{TenantID: tenant.ID, Seeder: seeder.Name})
	}
	return nil
}

// resolveSeeders returns the seeders named in names, deduplicated, in the
// order given, or every configured seeder when names is empty.
func (m *Manager) resolveSeeders(names ...string) ([]Seeder, error) {
	if len(m.config.Seeders) == 0 {
		return nil, errors.New("tenant-core: no tenant seeders configured in Config.Seeders")
	}

	var requested []string
	for _, name := range names {
		for _, part := range strings.Split(name, ",") {
			if part = strings.TrimSpace(part); part != "" && !slices.Contains(requested, part) {
				requested = append(requested, part)
			}
		}
	}
	if len(requested) == 0 {
		return slices.Clone(m.config.Seeders), nil
	}

	out := make([]Seeder, 0, len(requested))
	for _, name := range requested {
		i := slices.IndexFunc(m.config.Seeders, func(s Seeder) bool { return s.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("tenant-core: unknown tenant seeder %q", name)
		}
		out = append(out, m.config.Seeders[i])
	}
	return out, nil
}

// PruneSessions deletes expired session rows across tenant session stores.
func (m *Manager) PruneSessions(ctx context.Context) error {
	central := Central(ctx)
	tenants, err := m.List(central, WithStatus(StatusActive))
	if err != nil {
		return err
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return err
	}
	return iso.pruneSessions(central, tenants)
}

func (m *Manager) activeIsolator() (isolator, error) {
	m.mu.RLock()
	s := m.iso
	m.mu.RUnlock()

	if s == nil {
		if m.configErr != nil {
			return nil, m.configErr
		}
		return nil, errors.New("tenant-core: manager has no configured isolation")
	}
	return s, nil
}

func (m *Manager) defaultDBConfig() (db.Config, error) {
	m.mu.RLock()
	appCfg := m.appConfig
	m.mu.RUnlock()

	if appCfg == nil {
		return db.Config{}, errors.New("tenant-core: application config is unavailable; provide a Database callback")
	}

	conn := appCfg.Database.Connection
	if name := appCfg.Database.Default; name != "" {
		named, ok := appCfg.Database.Connections[name]
		if !ok {
			return db.Config{}, fmt.Errorf("tenant-core: unknown default database connection %q", name)
		}
		conn = named
	}
	if conn.URL == "" {
		return db.Config{}, errors.New("tenant-core: application DATABASE_URL is empty")
	}

	return db.Config{
		URL:            conn.URL,
		MaxConnections: conn.MaxConnections,
		WriteURL:       conn.WriteURL,
		ReadHosts:      slices.Clone(conn.ReadHosts),
		Sticky:         conn.Sticky,
		TimePrecision:  conn.TimePrecision,
		MaxLifetime:    conn.MaxLifetime,
		Init:           slices.Clone(conn.Init),
	}, nil
}

func (m *Manager) openConfiguredPool(central context.Context, cfg db.Config) (*db.DB, error) {
	conn, err := db.Open(cfg, m.config.Drivers...)
	if err != nil {
		return nil, err
	}

	cipher, err := crypt.From(central)
	if err != nil && !errors.Is(err, crypt.ErrMissingKey) {
		_ = conn.Close()
		return nil, err
	}

	centralDB := db.From(central)
	return conn.WithEncrypter(cipher).WithMorphs(centralDB.Morphs()...), nil
}

func (m *Manager) sessionLifetime(ctx context.Context) (lifetimeCfg config.Session) {
	m.mu.RLock()
	appCfg := m.appConfig
	m.mu.RUnlock()

	if appCfg != nil {
		lifetimeCfg = appCfg.Session
	} else if cfg := safeAppConfig(ctx); cfg != nil {
		lifetimeCfg = cfg.Session
	}
	lifetimeCfg.Table = cmp.Or(lifetimeCfg.Table, "sessions")
	return lifetimeCfg
}

func safeAppConfig(ctx context.Context) (cfg *config.Config) {
	defer func() {
		if recover() != nil {
			cfg = nil
		}
	}()
	return config.From(ctx)
}

// applyEnv reads the environment as defaults beneath Config: extra central
// hosts from TENANT_CORE_CENTRAL_HOSTS (comma-separated), and the catalogue
// cache from TENANT_CORE_CACHE_TTL (such as "30s") and TENANT_CORE_CACHE_STORE
// when Config leaves them empty. It rebuilds from Config every time, so a
// second Register gives the same result. The caller holds m.mu.
func (m *Manager) applyEnv(env *config.Env) error {
	hosts := make(map[string]bool, len(m.config.CentralHosts))
	for _, raw := range slices.Concat(m.config.CentralHosts, env.List("TENANT_CORE_CENTRAL_HOSTS")) {
		host, err := NormalizeHost(raw)
		if err != nil {
			return fmt.Errorf("tenant-core: invalid central host %q: %w", raw, err)
		}
		hosts[host] = true
	}
	m.centralHosts = hosts

	ttl := m.config.CacheTTL
	if ttl == 0 {
		ttl = env.Value("TENANT_CORE_CACHE_TTL", time.Duration(0), func(v string) (time.Duration, error) {
			d, err := time.ParseDuration(v)
			if err != nil {
				return 0, errors.New(`isn't a duration such as "30s"`)
			}
			return d, nil
		})
	}
	store := cmp.Or(m.config.CacheStore, env.String("TENANT_CORE_CACHE_STORE", ""))
	if m.cache == nil || m.cache.ttl != ttl || m.cache.store != store {
		m.cache = newCatalogCache(ttl, store)
	}
	return nil
}
