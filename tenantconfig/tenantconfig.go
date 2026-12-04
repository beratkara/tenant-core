// Package tenantconfig projects values from Tenant.Data onto named
// configuration keys for the duration of a tenant scope, so code can read
// "billing.vat_rate" without knowing where each tenant stores it.
//
// It is a plain package: add [Bootstrapper] to tenantcore.Config.Bootstrappers
// and read with [Value] or [String].
package tenantconfig

import (
	"context"
	"maps"

	tenantcore "github.com/beratkara/tenant-core"
)

type key struct{}

// Bootstrapper maps Tenant.Data keys to configuration keys:
//
//	tenantconfig.Bootstrapper(map[string]string{
//		"vat_rate":       "billing.vat_rate",
//		"smtp_from_name": "mail.from_name",
//	})
//
// Zero values such as 0 and false are kept; missing and nil values are not.
func Bootstrapper(dataToConfig map[string]string) tenantcore.Bootstrapper {
	mapping := maps.Clone(dataToConfig)
	return tenantcore.BootstrapperFunc(func(ctx context.Context, tenant tenantcore.Tenant) (context.Context, func(), error) {
		if len(mapping) == 0 || len(tenant.Data) == 0 {
			return ctx, nil, nil
		}
		overrides, ok := ctx.Value(key{}).(map[string]any)
		if ok {
			overrides = maps.Clone(overrides)
		} else {
			overrides = make(map[string]any, len(mapping))
		}
		for dataKey, cfgKey := range mapping {
			if v, ok := tenant.Data[dataKey]; ok && v != nil {
				overrides[cfgKey] = v
			}
		}
		return context.WithValue(ctx, key{}, overrides), nil, nil
	})
}

// Value returns the current tenant's value for configKey.
func Value(ctx context.Context, configKey string) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	overrides, ok := ctx.Value(key{}).(map[string]any)
	if !ok {
		return nil, false
	}
	v, ok := overrides[configKey]
	return v, ok
}

// String returns the current tenant's string value for configKey, or fallback.
func String(ctx context.Context, configKey, fallback string) string {
	if s, ok := func() (string, bool) { v, ok := Value(ctx, configKey); s, isStr := v.(string); return s, ok && isStr }(); ok {
		return s
	}
	return fallback
}
