package tenantcore

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// InternalPrefix is the reserved key prefix inside Tenant.Data for framework
// state (matching Stancl Tenancy's HasInternalKeys convention).
const InternalPrefix = "tenancy_"

// Status represents the lifecycle state of a tenant in the central catalogue.
type Status string

const (
	// StatusPending means the tenant record has been created, but database
	// or schema provisioning has not yet completed.
	StatusPending Status = "pending"

	// StatusActive means the tenant is fully provisioned and serving
	// requests and background jobs.
	StatusActive Status = "active"

	// StatusSuspended means traffic and background jobs for the tenant are
	// temporarily blocked until reactivated.
	StatusSuspended Status = "suspended"
)

// Valid reports whether s is a recognized tenant lifecycle status.
func (s Status) Valid() bool {
	switch s {
	case StatusPending, StatusActive, StatusSuspended:
		return true
	default:
		return false
	}
}

// IsolationMode identifies which database multi-tenancy architecture a Manager
// is running.
type IsolationMode string

const (
	// ModeSeparateDatabase gives each tenant its own database instance or file.
	ModeSeparateDatabase IsolationMode = "database"

	// ModeSeparateSchema places each tenant in its own schema inside a shared database.
	ModeSeparateSchema IsolationMode = "schema"

	// ModeSharedSchema stores all tenants in shared tables isolated by a tenant key column.
	ModeSharedSchema IsolationMode = "shared"
)

// Tenant is a customer or organization record stored in the central catalogue.
type Tenant struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Email     string         `json:"email,omitempty"`
	Phone     string         `json:"phone,omitempty"`
	OwnerID   string         `json:"owner_id,omitempty"`
	Status    Status         `json:"status"`
	Ready     bool           `json:"ready"`
	Data      map[string]any `json:"data,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// IsActive reports whether the tenant is provisioned and allowed to serve work.
func (t Tenant) IsActive() bool {
	return t.Status == StatusActive
}

// IsPending reports whether the tenant is still being provisioned.
func (t Tenant) IsPending() bool {
	return t.Status == StatusPending
}

// IsSuspended reports whether the tenant has been administratively suspended.
func (t Tenant) IsSuspended() bool {
	return t.Status == StatusSuspended
}

// Meta returns the raw metadata value stored under key in Data (preserving zero
// values such as 0 or false).
func (t Tenant) Meta(key string) (any, bool) {
	if t.Data == nil {
		return nil, false
	}
	v, ok := t.Data[key]
	return v, ok
}

// MetaString returns a string metadata value from Data, or "" if absent.
func (t Tenant) MetaString(key string) string {
	if t.Data == nil {
		return ""
	}
	val, _ := t.Data[key].(string)
	return val
}

// GetInternal reads an internal tenancy key ("tenancy_<key>") from Data.
func (t Tenant) GetInternal(key string) (any, bool) {
	return t.Meta(InternalPrefix + key)
}

// SetInternal writes an internal tenancy key ("tenancy_<key>") on t.Data in memory.
func (t *Tenant) SetInternal(key string, value any) {
	if t.Data == nil {
		t.Data = make(map[string]any)
	}
	if value == nil {
		delete(t.Data, InternalPrefix+key)
		return
	}
	t.Data[InternalPrefix+key] = value
}

// Clone returns a copy of Tenant with its Data map cloned so cached records
// cannot be mutated by callers.
func (t Tenant) Clone() Tenant {
	if t.Data != nil {
		t.Data = maps.Clone(t.Data)
	}
	return t
}

// Domain maps a normalized HTTP hostname to a tenant in the central catalogue,
// supporting both automatic platform subdomains and DNS-verified custom domains.
type Domain struct {
	Host                  string     `json:"host"`
	TenantID              string     `json:"tenant_id"`
	IsPrimary             bool       `json:"is_primary"`
	IsCustom              bool       `json:"is_custom"`
	VerificationToken     string     `json:"verification_token,omitempty"`
	VerifiedAt            *time.Time `json:"verified_at,omitempty"`
	VerificationError     string     `json:"verification_error,omitempty"`
	VerificationCheckedAt *time.Time `json:"verification_checked_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
}

// IsVerified reports whether the domain has completed ownership verification
// (platform subdomains are verified at creation; custom domains require DNS TXT).
func (d Domain) IsVerified() bool {
	return d.VerifiedAt != nil
}

// VerificationHost returns the full DNS hostname where the tenant should place
// its TXT verification record (for example, "_platform.test-tenant.com").
func (d Domain) VerificationHost(prefix string) string {
	p := cmp.Or(strings.Trim(strings.TrimSpace(prefix), "."), defaultVerifyPrefix)
	return p + "." + d.Host
}

// VerificationValue returns the expected DNS TXT record content (for example,
// "platform-verify=<token>").
func (d Domain) VerificationValue(tokenPrefix string) string {
	p := cmp.Or(tokenPrefix, defaultVerifyTokenPrefix)
	return p + d.VerificationToken
}

// URL returns the canonical HTTPS origin URL for this domain.
func (d Domain) URL() string {
	return "https://" + d.Host
}

// TenantPatch describes partial updates applied by Manager.Update.
type TenantPatch struct {
	Name    *string
	Email   *string
	Phone   *string
	OwnerID *string
	Data    map[string]any
}

// CreateOption customizes optional attributes and behavior when provisioning a tenant.
type CreateOption func(*createParams)

type createParams struct {
	name              string
	email             string
	phone             string
	ownerID           string
	data              map[string]any
	primary           bool
	steps             []func(ctx context.Context, tenant Tenant) error
	rollbackOnFailure bool
}

// WithName sets a human-readable display name for the tenant during creation.
func WithName(name string) CreateOption {
	return func(p *createParams) {
		p.name = strings.TrimSpace(name)
	}
}

// WithEmail sets the tenant's contact email address during creation.
func WithEmail(email string) CreateOption {
	return func(p *createParams) {
		p.email = strings.TrimSpace(email)
	}
}

// WithPhone sets the tenant's contact phone number during creation.
func WithPhone(phone string) CreateOption {
	return func(p *createParams) {
		p.phone = strings.TrimSpace(phone)
	}
}

// WithOwnerID records the primary owner's user identifier on the tenant record.
func WithOwnerID(ownerID string) CreateOption {
	return func(p *createParams) {
		p.ownerID = strings.TrimSpace(ownerID)
	}
}

// WithData attaches custom JSON metadata (such as company profile, VAT settings,
// or quotas) to the tenant during creation.
func WithData(data map[string]any) CreateOption {
	return func(p *createParams) {
		p.data = maps.Clone(data)
	}
}

// WithPrimaryDomain marks the domain passed to Create as the tenant's primary domain.
func WithPrimaryDomain() CreateOption {
	return func(p *createParams) {
		p.primary = true
	}
}

// WithProvisionStep runs step on the central context while Create provisions
// the tenant: after its database, schema, or rows exist and before
// Config.OnProvision. A failing step fails Create (and is rolled back with
// WithRollbackOnFailure). For a tenant that is already active, Create runs the
// step again, so steps must be idempotent. Packages build their CreateOptions
// on it, such as site.WithSubdomain.
func WithProvisionStep(step func(ctx context.Context, tenant Tenant) error) CreateOption {
	return func(p *createParams) {
		if step != nil {
			p.steps = append(p.steps, step)
		}
	}
}

// WithRollbackOnFailure discards both the partially created database/schema and
// the central tenant catalogue row if provisioning or OnProvision fails.
func WithRollbackOnFailure() CreateOption {
	return func(p *createParams) {
		p.rollbackOnFailure = true
	}
}

// ListOption filters the tenants returned by Manager.List.
type ListOption func(*listParams)

type listParams struct {
	status  Status
	ownerID string
	search  string
}

// WithStatus restricts Manager.List to tenants with the given lifecycle status.
func WithStatus(status Status) ListOption {
	return func(p *listParams) {
		p.status = status
	}
}

// WithOwner restricts Manager.List to tenants owned by ownerID.
func WithOwner(ownerID string) ListOption {
	return func(p *listParams) {
		p.ownerID = strings.TrimSpace(ownerID)
	}
}

// WithSearch filters Manager.List to tenants whose ID, Name, or Email contains
// query (case-insensitive on ASCII/SQLite/MySQL and portable SQL LIKE).
func WithSearch(query string) ListOption {
	return func(p *listParams) {
		p.search = strings.TrimSpace(query)
	}
}

var (
	tenantIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	dnsLabelPattern     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	schemePrefixPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)
)

// GenerateUUID generates a cryptographically random lowercase RFC 4122 UUIDv4
// suitable as an unguessable tenant identifier (matching Stancl's UUIDGenerator).
func GenerateUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("tenant-core: crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf(
		"%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

func randomHexToken(byteLen int) string {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		panic("tenant-core: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(buf)
}

// ValidateID checks whether id is a valid tenant identifier.
func ValidateID(id string) error {
	if !tenantIDPattern.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	return nil
}

// StripHostInput strips any accidental URL scheme ("https://"), path, query
// string, or port from user-entered domain input before normalizing it.
func StripHostInput(raw string) (string, error) {
	cleaned := strings.TrimSpace(strings.ToLower(raw))
	cleaned = schemePrefixPattern.ReplaceAllString(cleaned, "")
	if idx := strings.IndexAny(cleaned, "/?#"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	return NormalizeHost(cleaned)
}

// NormalizeHost validates a host or host:port authority and returns its
// canonical lowercase hostname (without port or trailing dot).
func NormalizeHost(authority string) (string, error) {
	if authority == "" {
		return "", fmt.Errorf("%w: empty host", ErrInvalidHost)
	}

	host := authority
	if parsedHost, port, err := net.SplitHostPort(authority); err == nil {
		if _, portErr := strconv.ParseUint(port, 10, 16); portErr != nil {
			return "", fmt.Errorf("%w: invalid port in %q", ErrInvalidHost, authority)
		}
		host = parsedHost
	}

	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		unwrapped := host[1 : len(host)-1]
		addr, err := netip.ParseAddr(unwrapped)
		if err != nil || !addr.Is6() {
			return "", fmt.Errorf("%w: invalid IPv6 literal %q", ErrInvalidHost, authority)
		}
		host = unwrapped
	}

	if addr, err := netip.ParseAddr(host); err == nil && addr.Zone() == "" {
		return addr.String(), nil
	}

	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) == 0 || len(host) > 253 {
		return "", fmt.Errorf("%w: %q", ErrInvalidHost, authority)
	}

	for _, label := range strings.Split(host, ".") {
		if !dnsLabelPattern.MatchString(label) {
			return "", fmt.Errorf("%w: %q", ErrInvalidHost, authority)
		}
	}

	return host, nil
}
