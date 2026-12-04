// Package site is the tenant-core package for tenant web sites: random
// platform subdomains under a zone, customer domains proven by a DNS TXT
// record, and the [Published] middleware that serves only verified domains
// and redirects secondary ones to the primary.
//
// It is a Laravel package. Install it after tenant-core in
// laravel.Options.Packages:
//
//	Packages: []laravel.Package{tenancy, site.New(func(c *site.Config) {
//		c.Zone = "example.com"
//	})},
//
// It adds the tenant-core:domain:custom, :verify, and :ensure-subdomains
// commands. Leave it out and tenants still have the domains added with
// Manager.AddDomain, which are verified from the start.
package site

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	tenantcore "github.com/beratkara/tenant-core"
	laravel "go.laravel.com"
	"go.laravel.com/web"
)

// TXTResolver looks up DNS TXT records. *net.Resolver implements it.
type TXTResolver interface {
	LookupTXT(ctx context.Context, host string) ([]string, error)
}

// Config configures the package. Register reads the environment first, then
// runs the configure functions given to [New].
type Config struct {
	// Zone is the base domain of automatic subdomains, such as
	// "example.com". TENANT_CORE_SITE_ZONE. Empty turns automatic
	// subdomains off.
	Zone string
	// VerifyPrefix is the label in front of a customer domain whose TXT
	// record proves ownership, such as "_tenantcore" for
	// _tenantcore.customer.com. TENANT_CORE_SITE_VERIFY_PREFIX.
	VerifyPrefix string
	// VerifyTokenPrefix starts the expected TXT value, such as
	// "tenant-verify=". TENANT_CORE_SITE_VERIFY_TOKEN_PREFIX.
	VerifyTokenPrefix string
	// SubdomainLength is the length of random subdomain labels.
	SubdomainLength int
	// SubdomainAlphabet is the character set of random subdomain labels.
	SubdomainAlphabet string
	// ReservedSubdomains are labels that are never generated or claimed, in
	// addition to www, app, api, admin, mail, and the like.
	// TENANT_CORE_SITE_RESERVED (comma-separated).
	ReservedSubdomains []string
	// DNSLookup resolves TXT records. Nil uses net.DefaultResolver.
	DNSLookup TXTResolver
}

const (
	defaultVerifyPrefix      = "_tenantcore"
	defaultVerifyTokenPrefix = "tenant-verify="
	defaultSubdomainLength   = 12
	defaultSubdomainAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"
)

var defaultReserved = []string{"www", "app", "api", "admin", "mail", "smtp", "imap", "ftp", "siteler", "cdn", "static"}

var (
	// ErrPlatformDomain is returned when a customer claims a host inside the
	// platform zone or a central host, or tries to remove a tenant's
	// platform subdomain. It renders as 422.
	ErrPlatformDomain = tenantcore.NewError("tenant-core: platform zone domain operation is not allowed", http.StatusUnprocessableEntity)
	// ErrReservedSubdomain is returned for a reserved label. It renders as
	// 422.
	ErrReservedSubdomain = tenantcore.NewError("tenant-core: domain label is reserved", http.StatusUnprocessableEntity)
)

// Site is the package and its service. Get it with [From].
type Site struct {
	configure []func(*Config)
	config    Config
}

// New returns the package, for laravel.Options.Packages.
func New(configure ...func(*Config)) *Site {
	return &Site{configure: configure}
}

// Register implements laravel.Package. It rebuilds the configuration from
// the environment and the configure functions every time.
func (s *Site) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		Zone:               env.String("TENANT_CORE_SITE_ZONE", ""),
		VerifyPrefix:       env.String("TENANT_CORE_SITE_VERIFY_PREFIX", defaultVerifyPrefix),
		VerifyTokenPrefix:  env.String("TENANT_CORE_SITE_VERIFY_TOKEN_PREFIX", defaultVerifyTokenPrefix),
		SubdomainLength:    defaultSubdomainLength,
		SubdomainAlphabet:  defaultSubdomainAlphabet,
		ReservedSubdomains: env.List("TENANT_CORE_SITE_RESERVED"),
	}
	for _, configure := range s.configure {
		configure(&cfg)
	}
	if cfg.Zone != "" {
		zone, err := tenantcore.NormalizeHost(cfg.Zone)
		if err != nil {
			return fmt.Errorf("site: invalid Zone %q: %w", cfg.Zone, err)
		}
		cfg.Zone = zone
	}
	if cfg.SubdomainLength < 4 {
		return fmt.Errorf("site: SubdomainLength %d is too short: use at least 4", cfg.SubdomainLength)
	}
	if len(cfg.SubdomainAlphabet) < 2 {
		return errors.New("site: SubdomainAlphabet needs at least two characters")
	}
	cfg.ReservedSubdomains = slices.Clone(cfg.ReservedSubdomains)
	s.config = cfg

	app.Services(s)
	app.Commands(&customCommand{}, &verifyCommand{}, &ensureCommand{})
	app.Errors(web.Errors{Ignore: func(err error) bool {
		return errors.Is(err, ErrPlatformDomain) || errors.Is(err, ErrReservedSubdomain)
	}})
	return nil
}

// From returns the Site installed on ctx's application. It panics when the
// package is not installed.
func From(ctx context.Context) *Site {
	return laravel.ServicesOf[*Site](ctx)
}

// Config returns the configuration Register settled on.
func (s *Site) Config() Config { return s.config }

// VerificationRecord returns the TXT record the customer must publish to
// prove they own d: its host and value.
func (s *Site) VerificationRecord(d tenantcore.Domain) (host, value string) {
	return d.VerificationHost(s.config.VerifyPrefix), d.VerificationValue(s.config.VerifyTokenPrefix)
}

func (s *Site) inZone(host string) bool {
	zone := s.config.Zone
	return zone != "" && host != zone && strings.HasSuffix(host, "."+zone)
}

func (s *Site) reserved(label string) bool {
	if slices.Contains(defaultReserved, label) {
		return true
	}
	return slices.ContainsFunc(s.config.ReservedSubdomains, func(r string) bool {
		return strings.EqualFold(strings.TrimSpace(r), label)
	})
}

func (s *Site) lookupTXT(ctx context.Context, host string) ([]string, error) {
	if s.config.DNSLookup != nil {
		return s.config.DNSLookup.LookupTXT(ctx, host)
	}
	return net.DefaultResolver.LookupTXT(ctx, host)
}
