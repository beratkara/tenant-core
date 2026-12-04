package tenantcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/beratkara/tenant-core/migrations"
	"go.laravel.com/db"
)

const (
	tenantsTable = migrations.TenantsTable
	domainsTable = migrations.DomainsTable
)

const tenantSelectCols = "id, name, email, phone, owner_id, status, ready, data, created_at, updated_at"
const domainSelectCols = "host, tenant_id, is_primary, is_custom, verification_token, verified_at, verification_error, verification_checked_at, created_at"

type tenantRow struct {
	ID        string     `db:"id"`
	Name      string     `db:"name"`
	Email     string     `db:"email"`
	Phone     string     `db:"phone"`
	OwnerID   string     `db:"owner_id"`
	Status    string     `db:"status"`
	Ready     bool       `db:"ready"`
	Data      *string    `db:"data"`
	CreatedAt *time.Time `db:"created_at"`
	UpdatedAt *time.Time `db:"updated_at"`
}

func (row tenantRow) toTenant() (Tenant, error) {
	status := Status(row.Status)
	if status == "" {
		if row.Ready {
			status = StatusActive
		} else {
			status = StatusPending
		}
	}

	var metadata map[string]any
	if row.Data != nil && *row.Data != "" {
		if err := json.Unmarshal([]byte(*row.Data), &metadata); err != nil {
			return Tenant{}, fmt.Errorf("tenant-core: decode metadata for %q: %w", row.ID, err)
		}
	}

	var createdAt, updatedAt time.Time
	if row.CreatedAt != nil {
		createdAt = *row.CreatedAt
	}
	if row.UpdatedAt != nil {
		updatedAt = *row.UpdatedAt
	}

	return Tenant{
		ID:        row.ID,
		Name:      row.Name,
		Email:     row.Email,
		Phone:     row.Phone,
		OwnerID:   row.OwnerID,
		Status:    status,
		Ready:     status == StatusActive,
		Data:      metadata,
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}, nil
}

type domainRow struct {
	Host                  string     `db:"host"`
	TenantID              string     `db:"tenant_id"`
	IsPrimary             bool       `db:"is_primary"`
	IsCustom              bool       `db:"is_custom"`
	VerificationToken     *string    `db:"verification_token"`
	VerifiedAt            *time.Time `db:"verified_at"`
	VerificationError     *string    `db:"verification_error"`
	VerificationCheckedAt *time.Time `db:"verification_checked_at"`
	CreatedAt             *time.Time `db:"created_at"`
}

func (row domainRow) toDomain() Domain {
	var createdAt time.Time
	if row.CreatedAt != nil {
		createdAt = *row.CreatedAt
	}
	var token, verErr string
	if row.VerificationToken != nil {
		token = *row.VerificationToken
	}
	if row.VerificationError != nil {
		verErr = *row.VerificationError
	}
	return Domain{
		Host:                  row.Host,
		TenantID:              row.TenantID,
		IsPrimary:             row.IsPrimary,
		IsCustom:              row.IsCustom,
		VerificationToken:     token,
		VerifiedAt:            row.VerifiedAt,
		VerificationError:     verErr,
		VerificationCheckedAt: row.VerificationCheckedAt,
		CreatedAt:             createdAt,
	}
}

func encodeMetadata(data map[string]any) (*string, error) {
	if len(data) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("tenant-core: encode metadata: %w", err)
	}
	text := string(raw)
	return &text, nil
}

func centralWriter(ctx context.Context) context.Context {
	central := Central(ctx)
	return db.Writer(central).Context(central)
}

// Find reads a tenant by ID from the central catalogue (including pending and
// suspended tenants). Returns ErrNotFound if the tenant does not exist.
func (m *Manager) Find(ctx context.Context, id string) (Tenant, error) {
	if !db.InTransaction(Central(ctx)) {
		if cached, ok := m.cache.getTenant(ctx, id); ok {
			return cached, nil
		}
	}

	row, err := db.SelectOne[tenantRow](
		centralWriter(ctx),
		"select "+tenantSelectCols+" from "+tenantsTable+" where id = ?",
		id,
	)
	if db.IsNotFound(err) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, err
	}

	tenant, err := row.toTenant()
	if err != nil {
		return Tenant{}, err
	}

	if !db.InTransaction(Central(ctx)) {
		m.cache.putTenant(ctx, tenant)
	}
	return tenant, nil
}

// FindByIDOrName looks up a tenant by exact ID first, falling back to an exact
// Name match.
func (m *Manager) FindByIDOrName(ctx context.Context, needle string) (Tenant, error) {
	if ValidateID(needle) == nil {
		if t, err := m.Find(ctx, needle); err == nil {
			return t, nil
		} else if !errors.Is(err, ErrNotFound) {
			return Tenant{}, err
		}
	}

	row, err := db.SelectOne[tenantRow](
		centralWriter(ctx),
		"select "+tenantSelectCols+" from "+tenantsTable+" where name = ? order by id limit 1",
		needle,
	)
	if db.IsNotFound(err) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, err
	}
	return row.toTenant()
}

// FindByDomain normalizes authority and resolves the owning tenant from the
// central catalogue. Returns ErrNotFound if no domain matches.
func (m *Manager) FindByDomain(ctx context.Context, authority string) (Tenant, error) {
	host, err := NormalizeHost(authority)
	if err != nil {
		return Tenant{}, err
	}
	tenant, _, err := m.findTenantAndDomainByHost(ctx, host)
	return tenant, err
}

func (m *Manager) findByNormalizedHost(ctx context.Context, host string) (Tenant, error) {
	tenant, _, err := m.findTenantAndDomainByHost(ctx, host)
	return tenant, err
}

func (m *Manager) findTenantAndDomainByHost(ctx context.Context, host string) (Tenant, Domain, error) {
	if !db.InTransaction(Central(ctx)) {
		if cachedTenant, cachedDom, ok := m.cache.getHostResolution(ctx, host); ok {
			return cachedTenant, cachedDom, nil
		}
	}

	queryCtx := centralWriter(ctx)
	domRow, err := db.SelectOne[domainRow](
		queryCtx,
		"select "+domainSelectCols+" from "+domainsTable+" where host = ?",
		host,
	)
	if db.IsNotFound(err) {
		return Tenant{}, Domain{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, Domain{}, err
	}

	tRow, err := db.SelectOne[tenantRow](
		queryCtx,
		"select "+tenantSelectCols+" from "+tenantsTable+" where id = ?",
		domRow.TenantID,
	)
	if db.IsNotFound(err) {
		return Tenant{}, Domain{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, Domain{}, err
	}

	tenant, err := tRow.toTenant()
	if err != nil {
		return Tenant{}, Domain{}, err
	}
	domain := domRow.toDomain()

	if !db.InTransaction(Central(ctx)) {
		m.cache.putHostResolution(ctx, host, tenant, domain)
	}
	return tenant, domain, nil
}

// List returns tenants from the central catalogue ordered by ID, optionally
// filtered by status, owner, or search query.
func (m *Manager) List(ctx context.Context, opts ...ListOption) ([]Tenant, error) {
	var params listParams
	for _, opt := range opts {
		if opt != nil {
			opt(&params)
		}
	}

	var clauses []string
	var args []any

	if params.status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, string(params.status))
	}
	if params.ownerID != "" {
		clauses = append(clauses, "owner_id = ?")
		args = append(args, params.ownerID)
	}
	if params.search != "" {
		pattern := "%" + strings.ToLower(params.search) + "%"
		clauses = append(clauses, "(lower(id) like ? or lower(name) like ? or lower(email) like ?)")
		args = append(args, pattern, pattern, pattern)
	}

	query := "select " + tenantSelectCols + " from " + tenantsTable
	if len(clauses) > 0 {
		query += " where " + strings.Join(clauses, " and ")
	}
	query += " order by id"

	rows, err := db.Select[tenantRow](centralWriter(ctx), query, args...)
	if err != nil {
		return nil, err
	}

	tenants := make([]Tenant, 0, len(rows))
	for _, row := range rows {
		tenant, convErr := row.toTenant()
		if convErr != nil {
			return nil, convErr
		}
		tenants = append(tenants, tenant)
	}
	return tenants, nil
}

// CreateAuto generates a cryptographically random UUID for the new tenant,
// provisions it with opts, and returns the resulting active Tenant record.
func (m *Manager) CreateAuto(ctx context.Context, domain string, opts ...CreateOption) (Tenant, error) {
	id := GenerateUUID()
	if err := m.Create(ctx, id, domain, opts...); err != nil {
		return Tenant{}, err
	}
	return m.Find(ctx, id)
}

// Create provisions a tenant (and optionally assigns domain when non-empty),
// prepares its database or schema according to the active isolation mode,
// runs Config.OnProvision if set, and marks the tenant active.
//
// Pass WithRollbackOnFailure() for API-driven signups so any failure during
// database/schema provisioning or OnProvision automatically drops partial
// resources and removes the central tenant row. Without WithRollbackOnFailure(),
// interrupted CLI provisioning remains in StatusPending so repeating Create
// resumes cleanly.
func (m *Manager) Create(ctx context.Context, id string, domain string, opts ...CreateOption) error {
	if err := ValidateID(id); err != nil {
		return err
	}

	var normalizedHost string
	if domain != "" {
		host, err := NormalizeHost(domain)
		if err != nil {
			return err
		}
		if m.centralHosts[host] {
			return fmt.Errorf("tenant-core: %q is reserved as a central host", host)
		}
		normalizedHost = host
	}

	if db.InTransaction(ctx) {
		return errors.New("tenant-core: provision tenants outside an existing transaction")
	}

	var params createParams
	for _, opt := range opts {
		if opt != nil {
			opt(&params)
		}
	}

	encodedData, err := encodeMetadata(params.data)
	if err != nil {
		return err
	}

	central := Central(ctx)
	now := clockNow(ctx)
	var existedBefore bool

	err = db.Transaction(central, func(tx context.Context) error {
		if _, findErr := m.Find(tx, id); findErr == nil {
			existedBefore = true
		}

		tenantValues := db.Values{
			"id":         id,
			"name":       params.name,
			"email":      params.email,
			"phone":      params.phone,
			"owner_id":   params.ownerID,
			"status":     string(StatusPending),
			"ready":      false,
			"data":       encodedData,
			"created_at": now,
			"updated_at": now,
		}
		if _, insertErr := db.Table(tenantsTable).InsertOrIgnore(tx, tenantValues); insertErr != nil {
			return insertErr
		}

		updates := db.Values{}
		if params.name != "" {
			updates["name"] = params.name
		}
		if params.email != "" {
			updates["email"] = params.email
		}
		if params.phone != "" {
			updates["phone"] = params.phone
		}
		if params.ownerID != "" {
			updates["owner_id"] = params.ownerID
		}
		if encodedData != nil {
			updates["data"] = encodedData
		}
		if len(updates) > 0 {
			updates["updated_at"] = now
			if _, updateErr := db.Table(tenantsTable).WhereEq("id", id).Update(tx, updates); updateErr != nil {
				return updateErr
			}
		}

		if normalizedHost != "" {
			if err := m.assignVerifiedDomainInTx(tx, id, normalizedHost, params.primary, now); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return err
	}
	m.invalidate(central, []string{id}, normalizedHost)

	tenant, err := m.Find(central, id)
	if err != nil {
		return err
	}
	if tenant.IsSuspended() {
		return ErrSuspended
	}
	if tenant.IsActive() {
		for _, step := range params.steps {
			if err := step(central, tenant); err != nil {
				return err
			}
		}
		return nil
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return err
	}

	rollbackIfRequested := func(cause error) error {
		if params.rollbackOnFailure && !existedBefore {
			m.discardFailedTenant(central, tenant)
		}
		return cause
	}

	if err := iso.provision(central, tenant); err != nil {
		return rollbackIfRequested(fmt.Errorf("provision tenant %q: %w", id, err))
	}

	for _, step := range params.steps {
		if err := step(central, tenant); err != nil {
			return rollbackIfRequested(err)
		}
	}
	if normalizedHost == "" && len(params.steps) > 0 {
		if primary, err := m.PrimaryDomain(central, id); err == nil {
			normalizedHost = primary.Host
		}
	}

	if m.config.OnProvision != nil {
		// OnProvision runs in one tenant transaction, so a failing seed
		// leaves no half-written rows behind.
		if err := iso.enter(central, tenant, func(tenantCtx context.Context) error {
			return Transaction(tenantCtx, func(txCtx context.Context) error {
				return m.config.OnProvision(txCtx, tenant)
			})
		}); err != nil {
			return rollbackIfRequested(fmt.Errorf("seed tenant %q: %w", id, err))
		}
	}

	_, err = db.Table(tenantsTable).WhereEq("id", id).Update(centralWriter(central), db.Values{
		"status":     string(StatusActive),
		"ready":      true,
		"updated_at": clockNow(central),
	})
	if err != nil {
		return rollbackIfRequested(err)
	}
	m.invalidate(central, []string{id})

	activated, err := m.Find(central, id)
	if err != nil {
		return err
	}
	dispatchEvent(central, TenantCreated{Tenant: activated, Domain: normalizedHost})
	return nil
}

// discardFailedTenant cleans up a tenant whose initial provisioning failed
// when WithRollbackOnFailure is enabled, suppressing secondary cleanup errors
// so the original provisioning cause is preserved.
func (m *Manager) discardFailedTenant(central context.Context, tenant Tenant) {
	if iso, err := m.activeIsolator(); err == nil {
		_ = iso.deprovision(central, tenant)
	}
	_, _ = db.Table(tenantsTable).WhereEq("id", tenant.ID).Delete(centralWriter(central))
	m.invalidate(central, []string{tenant.ID})
	dispatchEvent(central, TenantDeleted{TenantID: tenant.ID})
}

func (m *Manager) assignVerifiedDomainInTx(tx context.Context, tenantID, host string, primary bool, now time.Time) error {
	if primary {
		if _, err := db.Table(domainsTable).WhereEq("tenant_id", tenantID).Update(tx, db.Values{"is_primary": false}); err != nil {
			return err
		}
	}

	domainValues := db.Values{
		"host":        host,
		"tenant_id":   tenantID,
		"is_primary":  primary,
		"is_custom":   false,
		"verified_at": now,
		"created_at":  now,
	}
	if _, err := db.Table(domainsTable).InsertOrIgnore(tx, domainValues); err != nil {
		return err
	}

	owner, _, err := m.findTenantAndDomainByHost(tx, host)
	if err != nil {
		return err
	}
	if owner.ID != tenantID {
		return ErrDomainTaken
	}

	if primary {
		_, err = db.Table(domainsTable).WhereEq("host", host).Update(tx, db.Values{"is_primary": true})
		return err
	}
	return nil
}

// Update applies partial changes to a tenant's Name, Email, Phone, OwnerID,
// and/or Data map in a single update.
func (m *Manager) Update(ctx context.Context, id string, patch TenantPatch) (Tenant, error) {
	central := Central(ctx)

	// Read the stored row under a row lock inside the transaction (bypassing
	// the cache) so two concurrent patches of Data merge instead of one
	// overwriting the other.
	err := db.Transaction(centralWriter(central), func(tx context.Context) error {
		current, err := m.findLocked(tx, id)
		if err != nil {
			return err
		}

		updates := db.Values{"updated_at": clockNow(tx)}
		if patch.Name != nil {
			updates["name"] = strings.TrimSpace(*patch.Name)
		}
		if patch.Email != nil {
			updates["email"] = strings.TrimSpace(*patch.Email)
		}
		if patch.Phone != nil {
			updates["phone"] = strings.TrimSpace(*patch.Phone)
		}
		if patch.OwnerID != nil {
			updates["owner_id"] = strings.TrimSpace(*patch.OwnerID)
		}
		if patch.Data != nil {
			merged := maps.Clone(current.Data)
			if merged == nil {
				merged = make(map[string]any, len(patch.Data))
			}
			for k, v := range patch.Data {
				if v == nil {
					delete(merged, k)
				} else {
					merged[k] = v
				}
			}
			encoded, encErr := encodeMetadata(merged)
			if encErr != nil {
				return encErr
			}
			updates["data"] = encoded
		}

		_, err = db.Table(tenantsTable).WhereEq("id", id).Update(tx, updates)
		if err == nil {
			m.invalidate(tx, []string{id})
		}
		return err
	})
	if err != nil {
		return Tenant{}, err
	}

	updated, err := m.Find(central, id)
	if err == nil {
		dispatchEvent(central, TenantUpdated{Tenant: updated})
	}
	return updated, err
}

// findLocked reads tenant id with a row lock inside the transaction carried
// by tx, never consulting the cache.
func (m *Manager) findLocked(tx context.Context, id string) (Tenant, error) {
	row, err := db.Table(tenantsTable).WhereEq("id", id).LockForUpdate().First[tenantRow](tx)
	if db.IsNotFound(err) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, err
	}
	return row.toTenant()
}

// UpdateName updates a tenant's human-readable display name.
func (m *Manager) UpdateName(ctx context.Context, id string, name string) (Tenant, error) {
	return m.Update(ctx, id, TenantPatch{Name: &name})
}

// UpdateData merges custom metadata keys into a tenant's Data map. Keys mapped
// to nil are deleted; zero values such as 0, false, and "" are preserved.
func (m *Manager) UpdateData(ctx context.Context, id string, patch map[string]any) (Tenant, error) {
	return m.Update(ctx, id, TenantPatch{Data: patch})
}

// Suspend blocks HTTP requests and background jobs for an active tenant and
// retires any cached connection pool for that tenant.
func (m *Manager) Suspend(ctx context.Context, id string) error {
	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return err
	}
	if tenant.IsPending() {
		return ErrPending
	}
	if tenant.IsSuspended() {
		return nil
	}

	_, err = db.Table(tenantsTable).WhereEq("id", id).Update(centralWriter(central), db.Values{
		"status":     string(StatusSuspended),
		"ready":      false,
		"updated_at": clockNow(central),
	})
	if err != nil {
		return err
	}

	m.invalidate(central, []string{id})
	if iso, sErr := m.activeIsolator(); sErr == nil {
		_ = iso.evictPool(id)
	}
	dispatchEvent(central, TenantSuspended{TenantID: id})
	return nil
}

// Activate restores a suspended tenant back to StatusActive so it can serve
// traffic and background jobs again.
func (m *Manager) Activate(ctx context.Context, id string) error {
	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return err
	}
	if tenant.IsPending() {
		return ErrPending
	}
	if tenant.IsActive() {
		return nil
	}

	_, err = db.Table(tenantsTable).WhereEq("id", id).Update(centralWriter(central), db.Values{
		"status":     string(StatusActive),
		"ready":      true,
		"updated_at": clockNow(central),
	})
	if err != nil {
		return err
	}

	m.invalidate(central, []string{id})
	dispatchEvent(central, TenantActivated{TenantID: id})
	return nil
}

// Delete runs Config.BeforeDelete (if configured), deprovisions isolation
// resources (tolerating half-created pending tenants whose databases were never
// created), and removes the tenant and its cascading domains/modules/tokens
// from the central catalogue.
func (m *Manager) Delete(ctx context.Context, id string) error {
	if db.InTransaction(ctx) {
		return errors.New("tenant-core: delete tenants outside an existing transaction")
	}

	central := Central(ctx)
	tenant, err := m.Find(central, id)
	if err != nil {
		return err
	}

	iso, err := m.activeIsolator()
	if err != nil {
		return err
	}

	if m.config.BeforeDelete != nil {
		if err := m.config.BeforeDelete(central, tenant); err != nil {
			return fmt.Errorf("before delete tenant %q: %w", id, err)
		}
	}

	_, err = db.Table(tenantsTable).WhereEq("id", id).Update(centralWriter(central), db.Values{
		"status":     string(StatusSuspended),
		"ready":      false,
		"updated_at": clockNow(central),
	})
	if err != nil {
		return err
	}
	m.invalidate(central, []string{id})

	if deprovErr := iso.deprovision(central, tenant); deprovErr != nil && !tenant.IsPending() {
		return fmt.Errorf("deprovision tenant %q: %w", id, deprovErr)
	}

	if _, err := db.Table(tenantsTable).WhereEq("id", id).Delete(centralWriter(central)); err != nil {
		return err
	}

	m.invalidate(central, []string{id})
	dispatchEvent(central, TenantDeleted{TenantID: id})
	return nil
}
