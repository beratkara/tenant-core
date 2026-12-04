package tenantcore

// TenantCreated is dispatched via go.laravel.com/event when a tenant finishes
// provisioning and becomes active.
type TenantCreated struct {
	Tenant Tenant
	Domain string
}

// TenantUpdated is dispatched when a tenant's profile, contact fields, or
// metadata changes.
type TenantUpdated struct {
	Tenant Tenant
}

// TenantMigrated is dispatched after pending migrations are applied to a tenant.
type TenantMigrated struct {
	TenantID string
	Applied  int
}

// TenantSeeded is dispatched after a seeder finishes running inside a tenant.
type TenantSeeded struct {
	TenantID string
	Seeder   string
}

// TenantSuspended is dispatched when an active tenant is suspended.
type TenantSuspended struct {
	TenantID string
}

// TenantActivated is dispatched when a suspended tenant is reactivated.
type TenantActivated struct {
	TenantID string
}

// TenantDeleted is dispatched after a tenant and its resources are removed.
type TenantDeleted struct {
	TenantID string
}

// DomainAdded is dispatched when a platform or custom domain is assigned to a tenant.
type DomainAdded struct {
	Domain Domain
}

// DomainVerified is dispatched when a custom domain passes DNS TXT verification.
type DomainVerified struct {
	Domain Domain
}

// DomainRemoved is dispatched when a domain is unassigned from a tenant.
type DomainRemoved struct {
	Host     string
	TenantID string
}
