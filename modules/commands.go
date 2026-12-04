package modules

import (
	"context"
	"flag"
	"time"

	tenantcore "github.com/beratkara/tenant-core"
	laravel "go.laravel.com"
	"go.laravel.com/console"
)

type enableCommand struct {
	days int
	note string
}

func (*enableCommand) Name() string        { return "tenant-core:module:enable" }
func (*enableCommand) Description() string { return "Enable an entitlement module for a tenant" }

func (cmd *enableCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&cmd.days, "days", 0, "Optional trial/subscription duration in `days`")
	flags.StringVar(&cmd.note, "note", "", "Optional administrative `note`")
}

func (*enableCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Tenant identifier", Required: true},
		{Name: "MODULE", Description: "Module key (such as fleet or website)", Required: true},
	}
}

func (cmd *enableCommand) Run(ctx context.Context, c *console.Console) error {
	var opts []Option
	if cmd.days > 0 {
		now := tenantcore.Now(ctx)
		end := now.Add(time.Duration(cmd.days) * 24 * time.Hour)
		opts = append(opts, Window(&now, &end))
	}
	if cmd.note != "" {
		opts = append(opts, Note(cmd.note))
	}
	m, err := From(ctx).Enable(ctx, c.Args[0], c.Args[1], opts...)
	if err != nil {
		return err
	}
	c.Infof("%s: module %s enabled", m.TenantID, m.Key)
	return nil
}

type disableCommand struct{}

func (*disableCommand) Name() string        { return "tenant-core:module:disable" }
func (*disableCommand) Description() string { return "Disable an entitlement module for a tenant" }

func (*disableCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Tenant identifier", Required: true},
		{Name: "MODULE", Description: "Module key", Required: true},
	}
}

func (*disableCommand) Run(ctx context.Context, c *console.Console) error {
	if err := From(ctx).Disable(ctx, c.Args[0], c.Args[1]); err != nil {
		return err
	}
	c.Infof("%s: module %s disabled", c.Args[0], c.Args[1])
	return nil
}

type listCommand struct{}

func (*listCommand) Name() string        { return "tenant-core:module:list" }
func (*listCommand) Description() string { return "List a tenant's modules and their state" }

func (*listCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "ID", Description: "Tenant identifier", Required: true}}
}

func (*listCommand) Run(ctx context.Context, c *console.Console) error {
	list, err := From(ctx).List(ctx, c.Args[0])
	if err != nil {
		return err
	}
	now := tenantcore.Now(ctx)
	for _, m := range list {
		state := "disabled"
		switch {
		case m.ActiveAt(now):
			state = "active"
		case m.ExpiredAt(now):
			state = "expired"
		}
		c.Line(m.Key + ": " + state)
	}
	return nil
}
