package site

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"

	tenantcore "github.com/beratkara/tenant-core"
)

// WithSubdomain is a tenantcore.CreateOption that gives the new tenant a
// verified platform subdomain under Config.Zone (primary when it has no
// other primary domain):
//
//	tenancy.Create(ctx, "acme", "", site.WithSubdomain())
func WithSubdomain() tenantcore.CreateOption {
	return tenantcore.WithProvisionStep(func(ctx context.Context, tenant tenantcore.Tenant) error {
		_, err := From(ctx).EnsureSubdomain(ctx, tenant.ID)
		return err
	})
}

// EnsureSubdomain returns tenantID's platform subdomain, assigning a new
// random one when it has none.
func (s *Site) EnsureSubdomain(ctx context.Context, tenantID string) (tenantcore.Domain, error) {
	if s.config.Zone == "" {
		return tenantcore.Domain{}, errors.New("site: set Config.Zone (TENANT_CORE_SITE_ZONE) to assign subdomains")
	}
	tenancy := tenantcore.From(ctx)
	central := tenantcore.Central(ctx)
	domains, err := tenancy.Domains(central, tenantID)
	if err != nil {
		return tenantcore.Domain{}, err
	}
	hasPrimary := false
	for _, d := range domains {
		if !d.IsCustom && s.inZone(d.Host) {
			return d, nil
		}
		hasPrimary = hasPrimary || d.IsPrimary
	}
	host, err := s.freeSubdomain(central)
	if err != nil {
		return tenantcore.Domain{}, err
	}
	return tenancy.AddDomain(central, tenantID, host, !hasPrimary)
}

// EnsureAllSubdomains gives every active tenant a platform subdomain and
// returns how many tenants it checked.
func (s *Site) EnsureAllSubdomains(ctx context.Context) (int, error) {
	central := tenantcore.Central(ctx)
	tenants, err := tenantcore.From(ctx).List(central, tenantcore.WithStatus(tenantcore.StatusActive))
	if err != nil {
		return 0, err
	}
	for i, t := range tenants {
		if _, err := s.EnsureSubdomain(central, t.ID); err != nil {
			return i, err
		}
	}
	return len(tenants), nil
}

// RegenerateSubdomain replaces tenantID's platform subdomain with a new
// random one, keeping its primary status.
func (s *Site) RegenerateSubdomain(ctx context.Context, tenantID string) (tenantcore.Domain, error) {
	if s.config.Zone == "" {
		return tenantcore.Domain{}, errors.New("site: set Config.Zone (TENANT_CORE_SITE_ZONE) to regenerate subdomains")
	}
	tenancy := tenantcore.From(ctx)
	central := tenantcore.Central(ctx)
	domains, err := tenancy.Domains(central, tenantID)
	if err != nil {
		return tenantcore.Domain{}, err
	}
	var old *tenantcore.Domain
	otherPrimary := false
	for i := range domains {
		d := &domains[i]
		if old == nil && !d.IsCustom && s.inZone(d.Host) {
			old = d
			continue
		}
		otherPrimary = otherPrimary || d.IsPrimary
	}
	host, err := s.freeSubdomain(central)
	if err != nil {
		return tenantcore.Domain{}, err
	}
	makePrimary := (old != nil && old.IsPrimary) || !otherPrimary
	created, err := tenancy.AddDomain(central, tenantID, host, makePrimary)
	if err != nil {
		return tenantcore.Domain{}, err
	}
	if old != nil {
		if err := tenancy.RemoveDomain(central, old.Host); err != nil {
			return tenantcore.Domain{}, err
		}
	}
	return created, nil
}

// AddCustomDomain registers a customer's domain for tenantID, unverified
// until [Site.VerifyDomain] finds its TXT record. rawHost may carry a scheme
// and path, which are stripped. Hosts inside the zone, central hosts, and
// reserved labels are refused.
func (s *Site) AddCustomDomain(ctx context.Context, tenantID, rawHost string) (tenantcore.Domain, error) {
	host, err := tenantcore.StripHostInput(rawHost)
	if err != nil {
		return tenantcore.Domain{}, err
	}
	tenancy := tenantcore.From(ctx)
	if tenancy.IsCentralHost(host) {
		return tenantcore.Domain{}, fmt.Errorf("%w: %q is a central host", ErrPlatformDomain, host)
	}
	if zone := s.config.Zone; zone != "" && (host == zone || strings.HasSuffix(host, "."+zone)) {
		return tenantcore.Domain{}, fmt.Errorf("%w: %q is inside the platform zone %q", ErrPlatformDomain, host, zone)
	}
	if label, _, _ := strings.Cut(host, "."); strings.Count(host, ".") == 1 && s.reserved(label) {
		return tenantcore.Domain{}, fmt.Errorf("%w: %q", ErrReservedSubdomain, host)
	}
	return tenancy.AddUnverifiedDomain(ctx, tenantID, host)
}

// VerifyDomain looks up the TXT record of a customer domain and records the
// outcome. A missing record and a wrong value are stored on the domain with
// different messages. A resolver failure returns an error and leaves the
// domain as it was.
func (s *Site) VerifyDomain(ctx context.Context, rawHost string) (tenantcore.Domain, bool, error) {
	tenancy := tenantcore.From(ctx)
	central := tenantcore.Central(ctx)
	domain, err := tenancy.FindDomain(central, rawHost)
	if err != nil {
		return tenantcore.Domain{}, false, err
	}
	if !domain.IsCustom {
		return domain, true, nil
	}

	txtHost, expected := s.VerificationRecord(domain)
	records, err := s.lookupTXT(central, txtHost)
	if err != nil {
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
			return tenantcore.Domain{}, false, fmt.Errorf("site: TXT lookup for %q: %w", txtHost, err)
		}
		records = nil
	}

	matched := false
	for _, rec := range records {
		if strings.TrimSpace(rec) == expected {
			matched = true
			break
		}
	}
	problem := ""
	if !matched {
		problem = "TXT kaydı bulunamadı. Kaydı ekledinizse DNS yayılması birkaç saat sürebilir."
		if len(records) > 0 {
			problem = "TXT kaydı bulundu ama değeri eşleşmiyor. Kodu birebir kopyalayın."
		}
	}
	updated, err := tenancy.MarkDomainVerification(central, domain.Host, matched, problem)
	if err != nil {
		return tenantcore.Domain{}, false, err
	}
	return updated, matched, nil
}

// RemoveCustomDomain removes a customer domain. The tenant's platform
// subdomain cannot be removed this way ([ErrPlatformDomain]). When the
// removed domain was primary, another verified domain becomes primary.
func (s *Site) RemoveCustomDomain(ctx context.Context, rawHost string) error {
	tenancy := tenantcore.From(ctx)
	central := tenantcore.Central(ctx)
	domain, err := tenancy.FindDomain(central, rawHost)
	if err != nil {
		return err
	}
	if !domain.IsCustom {
		return ErrPlatformDomain
	}
	return tenancy.RemoveDomain(central, domain.Host)
}

func (s *Site) freeSubdomain(central context.Context) (string, error) {
	tenancy := tenantcore.From(central)
	for range 20 {
		label, err := randomLabel(s.config.SubdomainAlphabet, s.config.SubdomainLength)
		if err != nil {
			return "", err
		}
		if s.reserved(label) {
			continue
		}
		candidate := label + "." + s.config.Zone
		if tenancy.IsCentralHost(candidate) {
			continue
		}
		if _, err := tenancy.FindDomain(central, candidate); errors.Is(err, tenantcore.ErrDomainNotFound) {
			return candidate, nil
		}
	}
	return "", errors.New("site: could not find a free subdomain in 20 attempts")
}

func randomLabel(alphabet string, length int) (string, error) {
	limit := big.NewInt(int64(len(alphabet)))
	out := make([]byte, length)
	for i := range out {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		out[i] = alphabet[n.Int64()]
	}
	return string(out), nil
}
