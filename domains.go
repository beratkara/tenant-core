package tenantcore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"go.laravel.com/db"
)

var fqdnDomainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// AddDomain registers an immediately verified domain for an existing tenant.
// For customer-supplied domains that must pass DNS TXT verification before
// serving traffic, use the site package (or [Manager.AddUnverifiedDomain]).
func (m *Manager) AddDomain(ctx context.Context, tenantID string, domain string, primary ...bool) (Domain, error) {
	host, err := NormalizeHost(domain)
	if err != nil {
		return Domain{}, err
	}
	if m.centralHosts[host] {
		return Domain{}, fmt.Errorf("tenant-core: %q is reserved as a central host", host)
	}

	central := Central(ctx)
	if _, err := m.Find(central, tenantID); err != nil {
		return Domain{}, err
	}

	isPrimary := len(primary) > 0 && primary[0]
	now := clockNow(central)

	err = db.Transaction(central, func(tx context.Context) error {
		return m.assignVerifiedDomainInTx(tx, tenantID, host, isPrimary, now)
	})
	if err != nil {
		return Domain{}, err
	}

	m.invalidate(central, []string{tenantID}, host)

	created, err := m.FindDomain(central, host)
	if err != nil {
		return Domain{}, err
	}
	dispatchEvent(central, DomainAdded{Domain: created})
	return created, nil
}

// FindDomain returns the Domain record registered for authority, or
// ErrDomainNotFound if none exists.
func (m *Manager) FindDomain(ctx context.Context, authority string) (Domain, error) {
	host, err := StripHostInput(authority)
	if err != nil {
		return Domain{}, err
	}
	row, err := db.SelectOne[domainRow](
		centralWriter(ctx),
		"select "+domainSelectCols+" from "+domainsTable+" where host = ?",
		host,
	)
	if db.IsNotFound(err) {
		return Domain{}, ErrDomainNotFound
	}
	if err != nil {
		return Domain{}, err
	}
	return row.toDomain(), nil
}

// Domains lists all domains assigned to tenantID, ordered with primary and
// platform domains first.
func (m *Manager) Domains(ctx context.Context, tenantID string) ([]Domain, error) {
	central := Central(ctx)
	if _, err := m.Find(central, tenantID); err != nil {
		return nil, err
	}

	rows, err := db.Select[domainRow](
		centralWriter(central),
		"select "+domainSelectCols+" from "+domainsTable+" where tenant_id = ? order by is_primary desc, is_custom asc, host asc",
		tenantID,
	)
	if err != nil {
		return nil, err
	}

	domains := make([]Domain, 0, len(rows))
	for _, row := range rows {
		domains = append(domains, row.toDomain())
	}
	return domains, nil
}

// PrimaryDomain returns the primary verified domain for tenantID, falling back
// to any verified domain if none is currently marked primary.
func (m *Manager) PrimaryDomain(ctx context.Context, tenantID string) (Domain, error) {
	domains, err := m.Domains(ctx, tenantID)
	if err != nil {
		return Domain{}, err
	}

	for _, d := range domains {
		if d.IsPrimary && d.IsVerified() && m.isUsableDomain(d) {
			return d, nil
		}
	}
	for _, d := range domains {
		if d.IsVerified() && m.isUsableDomain(d) {
			return d, nil
		}
	}
	return Domain{}, ErrDomainNotFound
}

// MakePrimaryDomain atomically marks domain as the sole primary domain of its
// owning tenant. Unverified custom domains cannot be made primary.
func (m *Manager) MakePrimaryDomain(ctx context.Context, domain string) (Domain, error) {
	central := Central(ctx)
	current, err := m.FindDomain(central, domain)
	if err != nil {
		return Domain{}, err
	}
	if !current.IsVerified() {
		return Domain{}, ErrUnverifiedDomain
	}

	err = db.Transaction(central, func(tx context.Context) error {
		if _, err := db.Table(domainsTable).WhereEq("tenant_id", current.TenantID).Update(tx, db.Values{"is_primary": false}); err != nil {
			return err
		}
		_, err := db.Table(domainsTable).WhereEq("host", current.Host).Update(tx, db.Values{"is_primary": true})
		return err
	})
	if err != nil {
		return Domain{}, err
	}

	m.invalidate(central, []string{current.TenantID}, current.Host)
	return m.FindDomain(central, current.Host)
}

// RepairPrimaryDomain checks whether tenantID's current primary domain is both
// verified and usable; if not, it promotes the best verified domain to primary.
func (m *Manager) RepairPrimaryDomain(ctx context.Context, tenantID string) (*Domain, error) {
	domains, err := m.Domains(ctx, tenantID)
	if err != nil {
		return nil, err
	}

	for _, d := range domains {
		if d.IsPrimary && d.IsVerified() && m.isUsableDomain(d) {
			return nil, nil
		}
	}

	candidate, err := m.PrimaryDomain(ctx, tenantID)
	if errors.Is(err, ErrDomainNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	repaired, err := m.MakePrimaryDomain(ctx, candidate.Host)
	if err != nil {
		return nil, err
	}
	return &repaired, nil
}

// AddUnverifiedDomain registers host for tenantID with a fresh verification
// token. The domain resolves to nothing until [Manager.MarkDomainVerification]
// records it as verified. Ownership checks, such as a DNS TXT record, belong to
// the caller: the site package does them for customer domains.
func (m *Manager) AddUnverifiedDomain(ctx context.Context, tenantID string, rawHost string) (Domain, error) {
	host, err := StripHostInput(rawHost)
	if err != nil {
		return Domain{}, err
	}
	if len(host) < 4 || !fqdnDomainPattern.MatchString(host) {
		return Domain{}, fmt.Errorf("%w: %q", ErrInvalidHost, rawHost)
	}
	if m.centralHosts[host] {
		return Domain{}, fmt.Errorf("%w: %q is a central host", ErrDomainTaken, host)
	}

	central := Central(ctx)
	if _, err := m.Find(central, tenantID); err != nil {
		return Domain{}, err
	}

	token := randomHexToken(16)
	now := clockNow(central)
	err = db.Transaction(central, func(tx context.Context) error {
		values := db.Values{
			"host":               host,
			"tenant_id":          tenantID,
			"is_primary":         false,
			"is_custom":          true,
			"verification_token": token,
			"verified_at":        nil,
			"created_at":         now,
		}
		if _, err := db.Table(domainsTable).InsertOrIgnore(tx, values); err != nil {
			return err
		}
		existing, err := m.FindDomain(tx, host)
		if err != nil {
			return err
		}
		if existing.TenantID != tenantID {
			return ErrDomainTaken
		}
		return nil
	})
	if err != nil {
		return Domain{}, err
	}

	m.invalidate(central, []string{tenantID}, host)
	created, err := m.FindDomain(central, host)
	if err != nil {
		return Domain{}, err
	}
	dispatchEvent(central, DomainAdded{Domain: created})
	return created, nil
}

// MarkDomainVerification records the outcome of an ownership check on host:
// verified keeps (or sets) VerifiedAt, otherwise problem is stored as the
// domain's VerificationError and VerifiedAt is cleared. DomainVerified is
// dispatched when the domain is verified.
func (m *Manager) MarkDomainVerification(ctx context.Context, rawHost string, verified bool, problem string) (Domain, error) {
	central := Central(ctx)
	domain, err := m.FindDomain(central, rawHost)
	if err != nil {
		return Domain{}, err
	}

	now := clockNow(central)
	var verifiedAt *time.Time
	var verificationErr *string
	if verified {
		verifiedAt = domain.VerifiedAt
		if verifiedAt == nil {
			verifiedAt = &now
		}
	} else {
		verificationErr = &problem
	}

	_, err = db.Table(domainsTable).WhereEq("host", domain.Host).Update(centralWriter(central), db.Values{
		"verification_checked_at": now,
		"verified_at":             verifiedAt,
		"verification_error":      verificationErr,
	})
	if err != nil {
		return Domain{}, err
	}
	m.invalidate(central, []string{domain.TenantID}, domain.Host)

	updated, err := m.FindDomain(central, domain.Host)
	if err != nil {
		return Domain{}, err
	}
	if verified {
		dispatchEvent(central, DomainVerified{Domain: updated})
	}
	return updated, nil
}

// IsCentralHost reports whether host is one of the central hosts.
func (m *Manager) IsCentralHost(host string) bool {
	normalized, err := NormalizeHost(host)
	return err == nil && m.centralHosts[normalized]
}

// RemoveDomain removes any domain assignment unconditionally (used by system/CLI
// administration). Tenant-facing UI endpoints should call site.RemoveCustomDomain, which
// protects the automatic platform subdomain.
func (m *Manager) RemoveDomain(ctx context.Context, domain string) error {
	host, err := StripHostInput(domain)
	if err != nil {
		return err
	}

	central := Central(ctx)
	existing, err := m.FindDomain(central, host)
	if err != nil {
		return err
	}

	if _, err := db.Table(domainsTable).WhereEq("host", host).Delete(centralWriter(central)); err != nil {
		return err
	}

	m.invalidate(central, []string{existing.TenantID}, host)

	if existing.IsPrimary {
		_, _ = m.RepairPrimaryDomain(central, existing.TenantID)
	}

	dispatchEvent(central, DomainRemoved{Host: host, TenantID: existing.TenantID})
	return nil
}

func (m *Manager) isUsableDomain(d Domain) bool {
	return d.Host != "" && !m.centralHosts[d.Host]
}
