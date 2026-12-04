// Package impersonation is the tenant-core feature for one-time impersonation
// tokens: a central administrator issues a token, and the tenant application
// consumes it once to sign in as the target user.
//
// It is a Laravel package. Install it after tenant-core in
// laravel.Options.Packages:
//
//	Packages: []laravel.Package{tenancy, impersonation.New()},
//
// It brings its own central table and an hourly schedule entry that prunes
// expired tokens. Leave it out and neither exists.
package impersonation

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	tenantcore "github.com/beratkara/tenant-core"
	"github.com/beratkara/tenant-core/impersonation/migrations"
	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/schedule"
	"go.laravel.com/web"
)

// DefaultTTL is how long a token stays valid unless configured otherwise.
const DefaultTTL = 60 * time.Second

// ErrInvalid is returned for an unknown, replayed, expired, or wrong-tenant
// token. It renders as 403 Forbidden.
var ErrInvalid = tenantcore.NewError("tenant-core: invalid or expired impersonation token", http.StatusForbidden)

// ErrInTransaction is returned by [Impersonation.Consume] when ctx is inside
// a transaction on the central database (as in SharedSchema mode, where the
// tenant and the catalogue share a connection). The token delete would join
// that transaction, and a rollback by the caller would bring the token back
// to life, so Consume refuses instead.
var ErrInTransaction = errors.New("tenant-core: consume impersonation tokens outside a central database transaction")

// Config configures the feature.
type Config struct {
	// TTL is how long a token stays valid. Defaults to
	// TENANT_CORE_IMPERSONATION_TTL, then DefaultTTL.
	TTL time.Duration
	// DisablePruning turns off the hourly schedule entry that deletes expired
	// tokens.
	DisablePruning bool
}

// Impersonation is the package and its service. Get it with [From].
type Impersonation struct {
	configure []func(*Config)
	config    Config
}

// New returns the package, for laravel.Options.Packages. configure runs on
// every Register, after the environment is read.
func New(configure ...func(*Config)) *Impersonation {
	return &Impersonation{configure: configure}
}

// Register implements laravel.Package. It reads the environment each time,
// so calling it again rebuilds the same configuration.
func (imp *Impersonation) Register(app *laravel.Registrar) error {
	cfg := Config{TTL: app.Env().Value("TENANT_CORE_IMPERSONATION_TTL", DefaultTTL, parseDuration)}
	for _, configure := range imp.configure {
		configure(&cfg)
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultTTL
	}
	imp.config = cfg

	app.Services(imp)
	app.Migrations(migrations.All...)
	app.Errors(web.Errors{Ignore: func(err error) bool { return errors.Is(err, ErrInvalid) }})
	if !cfg.DisablePruning {
		app.Schedule(func(_ context.Context, s *schedule.Schedule) {
			s.Call("tenant-core:impersonation:prune", imp.Prune).Hourly()
		})
	}
	return nil
}

// From returns the Impersonation installed on ctx's application. It panics
// when the feature is not installed.
func From(ctx context.Context) *Impersonation {
	return laravel.ServicesOf[*Impersonation](ctx)
}

// Claim is the verified result of consuming a token.
type Claim struct {
	TenantID    string    `json:"tenant_id"`
	UserID      string    `json:"user_id"`
	RedirectURL string    `json:"redirect_url"`
	AuthGuard   string    `json:"auth_guard,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func hash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (imp *Impersonation) ttl() time.Duration {
	return cmp.Or(imp.config.TTL, DefaultTTL)
}

// CreateToken issues a random single-use token that lets an administrator
// sign in as userID inside tenantID, landing on redirectURL. Only its SHA-256
// hash is stored.
func (*Impersonation) CreateToken(ctx context.Context, tenantID, userID, redirectURL string, authGuard ...string) (string, error) {
	central := tenantcore.Central(ctx)
	if _, err := tenantcore.From(ctx).Find(central, tenantID); err != nil {
		return "", err
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "", ErrInvalid
	}
	guard := ""
	if len(authGuard) > 0 {
		guard = strings.TrimSpace(authGuard[0])
	}

	raw := tenantcore.RandomToken(32)
	err := db.Table(migrations.Table).Insert(tenantcore.CentralWriter(central), db.Values{
		"token_hash":   hash(raw),
		"tenant_id":    tenantID,
		"user_id":      userID,
		"redirect_url": cmp.Or(strings.TrimSpace(redirectURL), "/"),
		"auth_guard":   guard,
		"created_at":   tenantcore.Now(central),
	})
	if err != nil {
		return "", err
	}
	return raw, nil
}

// Consume validates raw inside the current tenant and deletes it, so it can
// never be used twice. The token dies on its first probe even when that probe
// comes from the wrong tenant or after the TTL. ttl overrides the configured
// TTL for this call. Call it outside any transaction on the central database
// (it returns [ErrInTransaction] otherwise).
func (imp *Impersonation) Consume(ctx context.Context, raw string, ttl ...time.Duration) (Claim, error) {
	tenantID, ok := tenantcore.Current(ctx)
	raw = strings.TrimSpace(raw)
	if !ok || raw == "" {
		return Claim{}, ErrInvalid
	}
	maxAge := imp.ttl()
	if len(ttl) > 0 && ttl[0] > 0 {
		maxAge = ttl[0]
	}

	type record struct {
		TenantID    string    `db:"tenant_id"`
		UserID      string    `db:"user_id"`
		RedirectURL string    `db:"redirect_url"`
		AuthGuard   string    `db:"auth_guard"`
		CreatedAt   time.Time `db:"created_at"`
	}

	central := tenantcore.CentralWriter(ctx)
	if db.InTransaction(central) {
		return Claim{}, ErrInTransaction
	}

	tokenHash := hash(raw)
	var claim Claim
	invalid := false
	// The transaction commits whenever the row was found, so the delete
	// sticks; the validation outcome is returned only after the commit.
	err := db.Transaction(central, func(tx context.Context) error {
		row, err := db.SelectOne[record](tx,
			"select tenant_id, user_id, redirect_url, auth_guard, created_at from "+migrations.Table+" where token_hash = ?",
			tokenHash)
		if db.IsNotFound(err) {
			invalid = true
			return nil
		}
		if err != nil {
			return err
		}
		deleted, err := db.Table(migrations.Table).WhereEq("token_hash", tokenHash).Delete(tx)
		if err != nil {
			return err
		}
		if deleted == 0 || row.TenantID != tenantID || tenantcore.Now(tx).Sub(row.CreatedAt) > maxAge {
			invalid = true
			return nil
		}
		claim = Claim(row)
		return nil
	})
	if err != nil {
		return Claim{}, err
	}
	if invalid {
		return Claim{}, ErrInvalid
	}
	return claim, nil
}

// Prune deletes tokens older than the TTL.
func (imp *Impersonation) Prune(ctx context.Context) error {
	cutoff := tenantcore.Now(ctx).Add(-imp.ttl())
	_, err := db.Table(migrations.Table).Where("created_at", "<", cutoff).Delete(tenantcore.CentralWriter(ctx))
	return err
}

func parseDuration(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, errors.New(`isn't a duration such as "60s"`)
	}
	return d, nil
}
