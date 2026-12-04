package tenantcore

import (
	"context"
	"time"

	"go.laravel.com/db"
)

// TenantHealth reports live connectivity and migration diagnostics for a
// tenant's database or schema. Health never panics and captures connection/migration
// errors inside Error so admin dashboards remain renderable even when a single
// tenant's database is unreachable.
type TenantHealth struct {
	TenantID          string        `json:"tenant_id"`
	Status            Status        `json:"status"`
	Mode              IsolationMode `json:"mode"`
	Reachable         bool          `json:"reachable"`
	AppliedMigrations int           `json:"applied_migrations"`
	PendingMigrations int           `json:"pending_migrations"`
	LatestMigration   string        `json:"latest_migration,omitempty"`
	Latency           time.Duration `json:"latency_ns"`
	Error             string        `json:"error,omitempty"`
}

// Health inspects whether tenantID's database/schema is reachable and whether
// its migrations are up to date, returning a non-throwing diagnostic summary.
func (m *Manager) Health(ctx context.Context, tenantID string) TenantHealth {
	central := Central(ctx)
	report := TenantHealth{
		TenantID: tenantID,
		Mode:     m.Mode(),
	}

	if db.InTransaction(ctx) {
		report.Error = ErrTransactionSwitch.Error()
		return report
	}

	tenant, err := m.Find(central, tenantID)
	if err != nil {
		report.Error = err.Error()
		return report
	}
	report.Status = tenant.Status

	iso, err := m.activeIsolator()
	if err != nil {
		report.Error = err.Error()
		return report
	}

	start := time.Now() // latency is wall-clock time, not the app clock
	err = iso.enter(central, tenant, func(tenantCtx context.Context) error {
		_, pingErr := db.Exec(tenantCtx, "select 1")
		return pingErr
	})
	report.Latency = time.Since(start)
	if err != nil {
		report.Error = err.Error()
		return report
	}

	report.Reachable = true
	statuses, statusErr := iso.migrationStatus(central, tenant)
	if statusErr != nil {
		report.Error = statusErr.Error()
		return report
	}

	highestBatch := 0
	for _, item := range statuses {
		if item.Batch == 0 {
			report.PendingMigrations++
			continue
		}
		report.AppliedMigrations++
		if item.Batch >= highestBatch {
			highestBatch = item.Batch
			report.LatestMigration = item.Name
		}
	}

	return report
}
