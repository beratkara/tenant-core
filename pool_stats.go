package tenantcore

import "github.com/beratkara/tenant-core/internal/pool"

// PoolStats reports live connection pool cache metrics for observability and
// health checks.
type PoolStats = pool.Stats
