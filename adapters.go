package tenantcore

import (
	"fmt"

	"github.com/beratkara/tenant-core/adapter"
)

// DatabaseAdapter is the engine adapter interface from the adapter package,
// re-exported so Config.Adapters reads naturally.
type DatabaseAdapter = adapter.Adapter

// RegisterDatabaseAdapter registers an adapter for URL schemes process-wide.
// It is shorthand for adapter.Register.
func RegisterDatabaseAdapter(a DatabaseAdapter, schemes ...string) {
	adapter.Register(a, schemes...)
}

// ValidateIdentifier checks whether name is a safe unquoted SQL identifier
// for a schema, table, or column.
func ValidateIdentifier(name string) error {
	return adapter.ValidateIdentifier(name)
}

func (m *Manager) adapterForURL(rawURL string) (adapter.Adapter, string, error) {
	scheme, err := adapter.Scheme(rawURL)
	if err != nil {
		return nil, "", err
	}

	if m != nil && m.config.Adapters != nil {
		if custom, ok := m.config.Adapters[scheme]; ok && custom != nil {
			return custom, scheme, nil
		}
	}

	found, ok := adapter.Lookup(scheme)
	if !ok {
		return nil, scheme, fmt.Errorf(
			"tenant-core: no DatabaseAdapter registered for scheme %q; call adapter.Register or set Config.Adapters",
			scheme,
		)
	}
	return found, scheme, nil
}
