package tenantcore_test

import (
	"testing"

	"github.com/beratkara/tenant-core/impersonation"
	"github.com/beratkara/tenant-core/internal/testapp"
	"github.com/beratkara/tenant-core/maintenance"
	"github.com/beratkara/tenant-core/modules"
	laravel "go.laravel.com"
	"go.laravel.com/schema"
)

var packageTables = []string{"tenant_core_modules", "tenant_core_impersonation_tokens"}

func TestCoreRunsWithoutTheOptionalPackages(t *testing.T) {
	client := testapp.New(t, []laravel.Package{testapp.Tenancy(t)})
	client.Command("tenant-core:create acme").AssertSuccessful()
	client.Command("tenant-core:status acme").AssertSuccessful()

	for _, table := range packageTables {
		if ok, err := schema.HasTable(client.Context(), table); err != nil || ok {
			t.Errorf("table %s exists without its package (%v)", table, err)
		}
	}
	for _, command := range []string{"tenant-core:module:enable acme fleet", "tenant-core:down acme"} {
		client.Command(command).AssertFailed()
	}
}

func TestInstalledPackagesBringTheirTablesAndCommands(t *testing.T) {
	client := testapp.New(t, []laravel.Package{testapp.Tenancy(t), modules.New(), impersonation.New(), maintenance.New()})
	for _, table := range packageTables {
		if ok, err := schema.HasTable(client.Context(), table); err != nil || !ok {
			t.Errorf("table %s is missing (%v)", table, err)
		}
	}
	client.Command("tenant-core:create acme").AssertSuccessful()
	client.Command("tenant-core:module:enable acme fleet").AssertSuccessful()
	client.Command("tenant-core:down acme").AssertSuccessful()
}

func TestRegisterRunsTwiceOnTheSamePackages(t *testing.T) {
	packages := []laravel.Package{testapp.Tenancy(t), modules.New(), impersonation.New(), maintenance.New()}
	for range 2 {
		client := testapp.New(t, packages)
		client.Command("tenant-core:create acme").AssertSuccessful()
		client.Command("tenant-core:module:enable acme fleet").AssertSuccessful()
	}
}
