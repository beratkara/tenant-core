package site

import (
	"context"

	laravel "go.laravel.com"
	"go.laravel.com/console"
)

type customCommand struct{}

func (*customCommand) Name() string { return "tenant-core:domain:custom" }
func (*customCommand) Description() string {
	return "Register a customer domain that must pass DNS TXT verification"
}

func (*customCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Tenant identifier", Required: true},
		{Name: "DOMAIN", Description: "Customer hostname", Required: true},
	}
}

func (*customCommand) Run(ctx context.Context, c *console.Console) error {
	s := From(ctx)
	d, err := s.AddCustomDomain(ctx, c.Args[0], c.Args[1])
	if err != nil {
		return err
	}
	host, value := s.VerificationRecord(d)
	c.Infof("%s -> %s (TXT %s = %s)", d.Host, d.TenantID, host, value)
	return nil
}

type verifyCommand struct{}

func (*verifyCommand) Name() string { return "tenant-core:domain:verify" }
func (*verifyCommand) Description() string {
	return "Check DNS TXT record and verify a customer domain"
}

func (*verifyCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "DOMAIN", Description: "Customer hostname to verify", Required: true}}
}

func (*verifyCommand) Run(ctx context.Context, c *console.Console) error {
	d, ok, err := From(ctx).VerifyDomain(ctx, c.Args[0])
	if err != nil {
		return err
	}
	if !ok {
		c.Warnf("%s: unverified (%s)", d.Host, d.VerificationError)
		return console.Exit(1)
	}
	c.Infof("%s: verified", d.Host)
	return nil
}

type ensureCommand struct{}

func (*ensureCommand) Name() string { return "tenant-core:domain:ensure-subdomains" }
func (*ensureCommand) Description() string {
	return "Give every active tenant a platform subdomain under the site zone"
}

func (*ensureCommand) Run(ctx context.Context, c *console.Console) error {
	n, err := From(ctx).EnsureAllSubdomains(ctx)
	if err != nil {
		return err
	}
	c.Infof("ensured subdomains for %d tenants", n)
	return nil
}
