package maintenance

import (
	"context"
	"flag"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/console"
)

type downCommand struct {
	message string
	retry   int
	allow   string
}

func (*downCommand) Name() string { return "tenant-core:down" }
func (*downCommand) Description() string {
	return "Put a single tenant into maintenance mode (503 Service Unavailable)"
}

func (cmd *downCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.message, "message", "", "Maintenance `message`")
	flags.IntVar(&cmd.retry, "retry", 0, "Retry-After header in `seconds`")
	flags.StringVar(&cmd.allow, "allow", "", "Comma-separated allowed IP/CIDR `list`")
}

func (*downCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "ID", Description: "Tenant identifier", Required: true}}
}

func (cmd *downCommand) Run(ctx context.Context, c *console.Console) error {
	var allowed []string
	for item := range strings.SplitSeq(cmd.allow, ",") {
		if item = strings.TrimSpace(item); item != "" {
			allowed = append(allowed, item)
		}
	}
	if _, err := Down(ctx, c.Args[0], Settings{Message: cmd.message, RetryAfterSeconds: cmd.retry, AllowedIPs: allowed}); err != nil {
		return err
	}
	c.Infof("%s: down for maintenance", c.Args[0])
	return nil
}

type upCommand struct{}

func (*upCommand) Name() string        { return "tenant-core:up" }
func (*upCommand) Description() string { return "Bring a tenant out of maintenance mode" }
func (*upCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "ID", Description: "Tenant identifier", Required: true}}
}

func (*upCommand) Run(ctx context.Context, c *console.Console) error {
	if _, err := Up(ctx, c.Args[0]); err != nil {
		return err
	}
	c.Infof("%s: live", c.Args[0])
	return nil
}
