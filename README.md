# Tenant Core

**Multi-tenancy for Laravel Go.**

Tenant Core turns a Laravel Go application into a SaaS that serves many customers (tenants). It binds each request to the right tenant, keeps every tenant's data apart, and provisions, migrates, and deletes tenants, while your application code stays almost unchanged.

```sh
go get github.com/beratkara/tenant-core
```

**Highlights**

- **Three isolation modes:** separate databases, separate schemas, or shared tables
- **Flexible identification:** domain, subdomain, `X-Tenant` header, URL path, or your own resolver
- **Transactions:** commit, rollback, savepoints, retries, and `AfterCommit`
- **Optional packages:** modules, impersonation, maintenance mode, custom domains
- **Built-in CLI:** `tenant-core:*` commands to create, migrate, seed, and maintain tenants
- **Many databases:** PostgreSQL, MySQL/MariaDB, SQLite, SQL Server, ClickHouse, Oracle, libSQL/Turso, and more

---

## Contents

1. [Quick Start](#quick-start)
2. [Isolation Modes](#isolation-modes)
3. [Identifying Tenants](#identifying-tenants)
4. [Working with Tenant Data](#working-with-tenant-data)
5. [Transactions](#transactions)
6. [Tenant Lifecycle](#tenant-lifecycle)
7. [Optional Packages](#optional-packages)
8. [Examples](#examples)
9. [Commands](#commands)
10. [Environment Variables](#environment-variables)

---

## Quick Start

Tenant Core is a Laravel package. Create it in `bootstrap/app.go` and add it to `Packages`:

```go
import (
    tenantcore "github.com/beratkara/tenant-core"
    "github.com/beratkara/tenant-core/migrations"
)

func Options() laravel.Options {
    tenancy := tenantcore.New(tenantcore.Config{
        Isolation:    tenantcore.SharedSchema{},
        CentralHosts: []string{"app.example.com", "localhost"},
        Migrations:   tenantMigrations.All,
    })

    return laravel.Options{
        Packages:   []laravel.Package{tenancy},
        Migrations: append(migrations.All, appMigrations.All...),
        // ...
    }
}
```

Create the central tables and your first tenant:

```sh
laravel migrate
laravel tenant-core:create --name="Test Tenant" --email="sample@test.com" acme acme.example.com
```

Every request to `acme.example.com` now runs in the context of the `acme` tenant.

---

## Isolation Modes

`Config.Isolation` decides how tenant data is separated. Application code is the same in all three modes, so you can switch later.

| Mode | How it separates data | When to use it |
| :--- | :--- | :--- |
| `SeparateDatabase` | A database per tenant (optionally a database user per tenant) | Strict isolation, per-tenant backups, compliance |
| `SeparateSchema` | A schema per tenant inside one database | Table-level isolation with simple operations |
| `SharedSchema` | Shared tables with a `tenant_id` column (plus optional RLS) | Many small tenants at the lowest cost |

```go
// A database per tenant
Isolation: tenantcore.SeparateDatabase{
    Database: func(ctx context.Context, id string) (db.Config, error) {
        return db.Config{URL: "postgres://app:secret@db.internal:5432/tenant_" + id}, nil
    },
    CreateDatabase: true,
    DropOnDelete:   true,
    MaxPools:       64,
},

// One database, a schema per tenant
Isolation: tenantcore.SeparateSchema{
    SearchPathFallback: []string{"public"},
    DropOnDelete:       true,
},

// One database, shared tables
Isolation: tenantcore.SharedSchema{
    PurgeTables: []string{"order_items", "orders"},
    SessionRLS:  true,
},
```

SQLite is enough for development and tests:

```go
Isolation: tenantcore.SeparateDatabase{
    Database:       tenantcore.SQLiteFilePerTenant("storage/tenants"),
    CreateDatabase: true,
},
```

The database engine is chosen from the URL scheme: `postgres`, `cockroachdb`, `timescaledb`, `mysql`, `mariadb`, `tidb`, `sqlite`, `duckdb`, `libsql`, `turso`, `sqlserver`, `clickhouse`, `oracle`. Add another engine with `tenantcore.RegisterDatabaseAdapter(adapter, "spanner")`.

---

## Identifying Tenants

By default every request is identified from its Host header. Hosts in `CentralHosts` belong to the central application, such as an admin panel or a sign-up page.

Route groups can use other methods:

```go
api := route.Middleware(
    tenancy.IdentifyByRequestData(tenantcore.RequestDataOptions{
        Header:     "X-Tenant",
        QueryParam: "tenant",
    }),
    tenancy.EnsureMember(func(r *web.Request, tenant tenantcore.Tenant) (bool, error) {
        user := r.User[models.User]()
        return user != nil && userBelongsTo(r, user.ID, tenant.ID)
    }),
)
api.Get("/api/orders", orders.Index)
```

| Middleware | Where the tenant comes from |
| :--- | :--- |
| `IdentifyByDomain()` | A registered domain |
| `IdentifyBySubdomain("example.com")` | `acme.example.com` → `acme` |
| `IdentifyByDomainOrSubdomain("example.com")` | Domain first, then subdomain |
| `IdentifyByRequestData(...)` | The `X-Tenant` header or the `?tenant=` parameter |
| `IdentifyByHeader("X-Tenant-ID")` | A header only |
| `IdentifyByPath(1)` | `/t/{tenant}/...` |
| `UniversalIdentify(resolver)` | A tenant if one matches, otherwise the central app |
| `IdentifyBy(resolver)` | Your own resolver |

Restrict access with the `tenantcore.TenantOnly{}`, `tenantcore.CentralOnly{}`, and `tenantcore.ScopeSessions{}` middleware. Set `DisableGlobalIdentify: true` to turn automatic identification off.

---

## Working with Tenant Data

In `SeparateDatabase` and `SeparateSchema` modes a request already runs on the tenant's connection, so the regular `model` functions work. In `SharedSchema` mode, embed `tenantcore.Owned` in your model and query through the Tenant Core helpers:

```go
type Order struct {
    ID int64 `json:"id"`
    tenantcore.Owned
    Number string `json:"number"`
}

orders, err := tenantcore.Query[Order](ctx).Get(ctx)
order, err := tenantcore.Find[Order](ctx, id)
err = tenantcore.Create(ctx, &Order{Number: "ORD-1"})
```

Migrations add the tenant column in one line:

```go
schema.Create(ctx, "orders", func(t *schema.Blueprint) {
    t.ID()
    tenantcore.AddTenantColumn(t)
    t.String("number")
})
```

### Validation rules

On shared tables `model.Unique` and `model.Exists` see every tenant's rows. Tenant Core's rules read the same way but look only at the current tenant:

```go
func (f *StoreOrder) Rules() validation.Rules {
    return validation.For(f,
        rule.Field(&f.Number, rule.Required, tenantcore.Unique[models.Order]()),
        rule.Field(&f.CustomerID, rule.Required, tenantcore.Exists[models.Customer]()),
    )
}
```

`Ignore`, `IgnoreCase`, `Where`, and `Message` work as they do on the `model` rules.

---

## Transactions

Every transaction function runs on the current tenant's own connection.

```go
// Commits when fn returns nil, rolls back on an error or a panic
err := tenantcore.Transaction(ctx, func(ctx context.Context) error {
    if err := tenantcore.Create(ctx, &order); err != nil {
        return err
    }
    return tenantcore.Create(ctx, &invoice)
})

// Retries on deadlocks and lock timeouts
err = tenantcore.TransactionWithAttempts(ctx, 3, fn)

// Manual control
tx, err := tenantcore.Begin(ctx)
if err != nil {
    return err
}
defer tx.Rollback()
if err := tenantcore.Create(tx.Context(), &order); err != nil {
    return err
}
return tx.Commit()
```

- A nested `Transaction` opens a savepoint; an inner error rolls back only its own writes.
- `tenantcore.AfterCommit(ctx, fn)` holds work until the commit and drops it on rollback.
- `tenancy.RunInTransaction(ctx, "acme", fn)` enters a tenant and runs in a single transaction.
- `tenantcore.CentralTransaction(ctx, fn)` runs on the central database.

---

## Tenant Lifecycle

```go
err := tenancy.Create(ctx, "acme", "acme.example.com",
    tenantcore.WithName("Test Tenant"),
    tenantcore.WithRollbackOnFailure(),
)

tenant, err := tenancy.CreateAuto(ctx, "", tenantcore.WithName("Test Tenant"))
```

`Create` prepares the database or schema, runs the tenant migrations, and calls the `OnProvision` hook inside one transaction. With `WithRollbackOnFailure`, a failed setup is undone completely.

```go
tenantcore.Config{
    OnProvision: func(ctx context.Context, t tenantcore.Tenant) error {
        return tenantcore.Create(ctx, &models.Setting{Key: "currency", Value: "USD"})
    },
    BeforeDelete: func(ctx context.Context, t tenantcore.Tenant) error {
        return releaseResources(ctx, t.ID)
    },
    Seeders: []tenantcore.Seeder{
        {Name: "app:demo", Run: seedDemo},
    },
}
```

Manage tenants in code with `Suspend`, `Activate`, `Delete`, `Run`, and `Seed`. `tenancy.Health(ctx, "acme")` reports connectivity, latency, and migration status without returning an error.

---

## Optional Packages

Extra features are separate Laravel packages. Install only the ones you need, after the core; a package you leave out adds no tables, commands, or scheduled tasks.

```go
Packages: []laravel.Package{
    tenancy,
    modules.New(),
    impersonation.New(func(c *impersonation.Config) { c.TTL = 2 * time.Minute }),
    maintenance.New(),
    site.New(func(c *site.Config) { c.Zone = "example.com" }),
},
```

| Package | What it provides |
| :--- | :--- |
| `modules` | Time-bounded module entitlements: `modules.From(ctx).Enable/Disable/Active` and the `modules.Require{Key: "reports"}` middleware |
| `impersonation` | One-time sign-in tokens for support staff: `impersonation.From(ctx).CreateToken/Consume` |
| `maintenance` | Per-tenant maintenance mode: `maintenance.Check{}` with an IP allow list, excluded paths, and `Retry-After` |
| `site` | Random platform subdomains, custom domains verified by DNS TXT, and 301 redirects to the primary domain |
| `tenantconfig` | A bootstrapper that maps `Tenant.Data` fields to config values when a tenant is entered |
| `resourcesync` | Spreads shared records to tenants without sync loops |

### Custom domains (`site`)

```go
tenant, err := tenancy.CreateAuto(ctx, "", tenantcore.WithName("Test Tenant"), site.WithSubdomain())
// → k7m2x9qp4hzt.example.com

domain, err := site.From(ctx).AddCustomDomain(ctx, tenant.ID, "test-tenant.com")
host, value := site.From(ctx).VerificationRecord(domain)
// The customer adds: TXT _tenantcore.test-tenant.com "tenant-verify=..."

domain, ok, err := site.From(ctx).VerifyDomain(ctx, "test-tenant.com")
```

On public sites, the `site.Published{}` middleware answers 404 for unverified domains and redirects secondary domains to the primary domain with a 301:

```go
route.Middleware(tenancy.IdentifyByDomain(), site.Published{})
```

---

## Examples

### Sign-up on the central site

A visitor signs up on `app.example.com` and gets their own tenant with a random subdomain:

```go
type SignUp struct {
    Company string `json:"company"`
    Email   string `json:"email"`
}

func (f *SignUp) Rules() validation.Rules {
    return validation.For(f,
        rule.Field(&f.Company, rule.Required, rule.Max(100)),
        rule.Field(&f.Email, rule.Required, rule.Email),
    )
}

func Store(r *web.Request) *web.Response {
    form, err := r.Validate[SignUp]()
    if err != nil {
        return web.Fail(err)
    }

    tenant, err := tenantcore.From(r).CreateAuto(r, "",
        tenantcore.WithName(form.Company),
        tenantcore.WithEmail(form.Email),
        tenantcore.WithRollbackOnFailure(),
        site.WithSubdomain(),
    )
    if err != nil {
        return web.Fail(err)
    }

    return web.Created(tenant)
}
```

### A tenant API resource

The handler is plain Laravel Go. Reads, writes, and validation stay inside the current tenant:

```go
type StoreProduct struct {
    SKU        string `json:"sku"`
    Name       string `json:"name"`
    CategoryID int64  `json:"category_id"`
}

func (f *StoreProduct) Rules() validation.Rules {
    return validation.For(f,
        rule.Field(&f.SKU, rule.Required, tenantcore.Unique[models.Product]()),
        rule.Field(&f.Name, rule.Required, rule.Max(255)),
        rule.Field(&f.CategoryID, rule.Required, tenantcore.Exists[models.Category]()),
    )
}

func Index(r *web.Request) *web.Response {
    products, err := tenantcore.Query[models.Product](r).OrderBy("name").Get(r)
    if err != nil {
        return web.Fail(err)
    }
    return web.JSON(products)
}

func Store(r *web.Request) *web.Response {
    form, err := r.Validate[StoreProduct]()
    if err != nil {
        return web.Fail(err)
    }

    product := models.Product{SKU: form.SKU, Name: form.Name, CategoryID: form.CategoryID}
    if err := tenantcore.Create(r, &product); err != nil {
        return web.Fail(err)
    }
    return web.Created(product)
}
```

### Queued jobs

Embed `tenantcore.Job` and the worker runs the job inside the tenant that dispatched it:

```go
type SendInvoice struct {
    tenantcore.Job
    InvoiceID int64 `json:"invoice_id"`
}

func (j SendInvoice) Handle(ctx context.Context) error {
    invoice, err := tenantcore.Find[models.Invoice](ctx, j.InvoiceID)
    if err != nil {
        return err
    }
    return mail.Send(ctx, invoiceMail(invoice))
}

// In a handler, after the invoice is saved:
_, err := queue.Dispatch(r, SendInvoice{Job: tenantcore.MustJobFrom(r), InvoiceID: invoice.ID})
```

### Scheduled work for every tenant

`ForEach` runs a function inside each active tenant in turn:

```go
func Schedule(ctx context.Context, s *schedule.Schedule) {
    s.Call("close-expired-orders", func(ctx context.Context) error {
        return tenantcore.From(ctx).ForEach(ctx, func(ctx context.Context, t tenantcore.Tenant) error {
            _, err := tenantcore.Table(ctx, "orders").
                Where("status", "=", "pending").
                Where("expires_at", "<", tenantcore.Now(ctx)).
                Update(ctx, db.Values{"status": "expired"})
            return err
        })
    }).Hourly()
}
```

### Paid features

With the `modules` package, a route group serves only tenants that have the module turned on:

```go
reports := route.Middleware(modules.Require{Key: "reports"})
reports.Get("/reports", reportHandlers.Index)
```

```sh
laravel tenant-core:module:enable --days=30 acme reports
```

---

## Commands

```sh
# Tenants
laravel tenant-core:create --name="Test Tenant" --email="sample@test.com" acme acme.example.com
laravel tenant-core:create --uuid --name="Test Tenant" --rollback-on-fail
laravel tenant-core:list --status=active --search=test
laravel tenant-core:status acme
laravel tenant-core:suspend acme
laravel tenant-core:activate acme
laravel tenant-core:delete --force acme

# Database
laravel tenant-core:migrate
laravel tenant-core:migrate-fresh --force acme
laravel tenant-core:seed --seeder=app:demo acme
laravel tenant-core:health

# Domains
laravel tenant-core:domain:add --primary acme shop.example.com
laravel tenant-core:domain:remove shop.example.com
laravel tenant-core:sessions:prune

# site package
laravel tenant-core:domain:custom acme test-tenant.com
laravel tenant-core:domain:verify test-tenant.com
laravel tenant-core:domain:ensure-subdomains

# modules package
laravel tenant-core:module:enable --days=30 acme reports
laravel tenant-core:module:disable acme reports
laravel tenant-core:module:list acme

# maintenance package
laravel tenant-core:down --message="Scheduled maintenance" --retry=120 --allow=10.0.0.0/8 acme
laravel tenant-core:up acme
```

---

## Environment Variables

| Variable | Description |
| :--- | :--- |
| `TENANT_CORE_CENTRAL_HOSTS` | Central hosts (comma-separated) |
| `TENANT_CORE_CACHE_TTL` | Catalogue cache lifetime, such as `30s` |
| `TENANT_CORE_CACHE_STORE` | Cache store shared across servers, such as `redis` |
| `TENANT_CORE_IMPERSONATION_TTL` | Impersonation token lifetime (default `60s`) |
| `TENANT_CORE_SITE_ZONE` | Zone for platform subdomains, such as `example.com` |
| `TENANT_CORE_SITE_VERIFY_PREFIX` | TXT record prefix (default `_tenantcore`) |
| `TENANT_CORE_SITE_VERIFY_TOKEN_PREFIX` | TXT value prefix (default `tenant-verify=`) |
| `TENANT_CORE_SITE_RESERVED` | Extra reserved subdomains (comma-separated) |

---

## Tests

```sh
go vet ./...
go test -race ./...
```

## License

Tenant Core is open-source software licensed under the [MIT license](LICENSE).
