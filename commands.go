package tenantcore

import (
	"context"
	"flag"
	"fmt"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
)

func (m *Manager) commands() []laravel.Command {
	return []laravel.Command{
		&createCommand{manager: m},
		&listCommand{manager: m},
		&statusCommand{manager: m},
		&healthCommand{manager: m},
		&migrateCommand{manager: m},
		&migrateFreshCommand{manager: m},
		&seedCommand{manager: m},
		&suspendCommand{manager: m},
		&activateCommand{manager: m},
		&deleteCommand{manager: m},
		&domainAddCommand{manager: m},
		&domainRemoveCommand{manager: m},
		&pruneSessionsCommand{manager: m},
	}
}

// --- tenant-core:create ---

type createCommand struct {
	manager  *Manager
	uuid     bool
	name     string
	email    string
	phone    string
	ownerID  string
	primary  bool
	rollback bool
}

func (*createCommand) Name() string { return "tenant-core:create" }
func (*createCommand) Description() string {
	return "Provision a tenant and optionally assign a domain"
}

func (cmd *createCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&cmd.uuid, "uuid", false, "Generate a random UUID for the tenant ID when ID is omitted")
	flags.StringVar(&cmd.name, "name", "", "Human-readable display `name` for the tenant")
	flags.StringVar(&cmd.email, "email", "", "Contact `email` address for the tenant")
	flags.StringVar(&cmd.phone, "phone", "", "Contact `phone` number for the tenant")
	flags.StringVar(&cmd.ownerID, "owner", "", "Owner user `id` for the tenant")
	flags.BoolVar(&cmd.primary, "primary", false, "Mark the assigned domain as primary")
	flags.BoolVar(&cmd.rollback, "rollback-on-fail", false, "Discard database and row if provisioning fails")
}

func (*createCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Unique tenant identifier (or omit with --uuid)", Required: false},
		{Name: "DOMAIN", Description: "Optional hostname to assign to the tenant", Required: false},
	}
}

func (cmd *createCommand) Run(ctx context.Context, c *console.Console) error {
	var id, domain string
	switch {
	case len(c.Args) == 0 && cmd.uuid:
		id = GenerateUUID()
	case len(c.Args) >= 1:
		id = c.Args[0]
		if len(c.Args) > 1 {
			domain = c.Args[1]
		}
	default:
		return fmt.Errorf("tenant-core: specify <ID> or pass --uuid")
	}

	var opts []CreateOption
	if cmd.name != "" {
		opts = append(opts, WithName(cmd.name))
	}
	if cmd.email != "" {
		opts = append(opts, WithEmail(cmd.email))
	}
	if cmd.phone != "" {
		opts = append(opts, WithPhone(cmd.phone))
	}
	if cmd.ownerID != "" {
		opts = append(opts, WithOwnerID(cmd.ownerID))
	}
	if cmd.primary {
		opts = append(opts, WithPrimaryDomain())
	}
	if cmd.rollback {
		opts = append(opts, WithRollbackOnFailure())
	}

	if err := cmd.manager.Create(ctx, id, domain, opts...); err != nil {
		return err
	}

	if domain != "" {
		c.Infof("%s: provisioned (%s)", id, domain)
	} else {
		c.Infof("%s: provisioned", id)
	}
	return nil
}

// --- tenant-core:list ---

type listCommand struct {
	manager *Manager
	status  string
	ownerID string
	search  string
}

func (*listCommand) Name() string        { return "tenant-core:list" }
func (*listCommand) Description() string { return "List registered tenants in the central catalogue" }

func (cmd *listCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.status, "status", "", "Filter by `status` (pending, active, suspended)")
	flags.StringVar(&cmd.ownerID, "owner", "", "Filter by owner user `id`")
	flags.StringVar(&cmd.search, "search", "", "Search by ID, name, or email `query`")
}

func (cmd *listCommand) Run(ctx context.Context, c *console.Console) error {
	var opts []ListOption
	if cmd.status != "" {
		st := Status(strings.ToLower(strings.TrimSpace(cmd.status)))
		if !st.Valid() {
			return fmt.Errorf("tenant-core: invalid status filter %q (expected pending, active, or suspended)", cmd.status)
		}
		opts = append(opts, WithStatus(st))
	}
	if cmd.ownerID != "" {
		opts = append(opts, WithOwner(cmd.ownerID))
	}
	if cmd.search != "" {
		opts = append(opts, WithSearch(cmd.search))
	}

	tenants, err := cmd.manager.List(ctx, opts...)
	if err != nil {
		return err
	}

	if len(tenants) == 0 {
		c.Info("No tenants found.")
		return nil
	}

	for _, t := range tenants {
		domains, err := cmd.manager.Domains(ctx, t.ID)
		if err != nil {
			return err
		}
		hosts := make([]string, 0, len(domains))
		for _, d := range domains {
			suffix := ""
			if !d.IsVerified() {
				suffix = "?"
			} else if d.IsPrimary {
				suffix = "*"
			}
			hosts = append(hosts, d.Host+suffix)
		}

		label := t.ID
		if t.Name != "" {
			label = fmt.Sprintf("%s (%s)", t.ID, t.Name)
		}
		if len(hosts) > 0 {
			c.Line(fmt.Sprintf("%s: %s [%s]", label, t.Status, strings.Join(hosts, ", ")))
		} else {
			c.Line(fmt.Sprintf("%s: %s", label, t.Status))
		}
	}
	return nil
}

// --- tenant-core:status ---

type statusCommand struct {
	manager *Manager
}

func (*statusCommand) Name() string { return "tenant-core:status" }
func (*statusCommand) Description() string {
	return "Show provisioning, domain, module, and migration status for a tenant"
}

func (*statusCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Tenant identifier", Required: true},
	}
}

func (cmd *statusCommand) Run(ctx context.Context, c *console.Console) error {
	tenant, err := cmd.manager.Find(ctx, c.Args[0])
	if err != nil {
		return err
	}

	switch tenant.Status {
	case StatusPending:
		c.Line(fmt.Sprintf("%s: pending", tenant.ID))
		return nil
	case StatusSuspended:
		c.Line(fmt.Sprintf("%s: suspended", tenant.ID))
	default:
		c.Line(fmt.Sprintf("%s: ready", tenant.ID))
	}

	domains, err := cmd.manager.Domains(ctx, tenant.ID)
	if err != nil {
		return err
	}
	for _, d := range domains {
		state := "verified"
		if !d.IsVerified() {
			state = "unverified"
		}
		if d.IsPrimary {
			c.Line(fmt.Sprintf("domain: %s (primary, %s)", d.Host, state))
		} else {
			c.Line(fmt.Sprintf("domain: %s (%s)", d.Host, state))
		}
	}

	rows, err := cmd.manager.MigrationStatus(ctx, tenant.ID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Batch == 0 {
			c.Line(fmt.Sprintf("%s: pending", row.Name))
		} else {
			c.Line(fmt.Sprintf("%s: batch %d", row.Name, row.Batch))
		}
	}
	return nil
}

// --- tenant-core:health ---

type healthCommand struct {
	manager *Manager
}

func (*healthCommand) Name() string { return "tenant-core:health" }
func (*healthCommand) Description() string {
	return "Probe database connectivity and migration state for tenants"
}

func (*healthCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Optional tenant IDs to check", Many: true},
	}
}

func (cmd *healthCommand) Run(ctx context.Context, c *console.Console) error {
	ids := c.Args
	if len(ids) == 0 {
		tenants, err := cmd.manager.List(ctx)
		if err != nil {
			return err
		}
		for _, t := range tenants {
			ids = append(ids, t.ID)
		}
	}

	unhealthy := 0
	for _, id := range ids {
		report := cmd.manager.Health(ctx, id)
		if report.Reachable {
			c.Line(fmt.Sprintf("%s: reachable (%d applied, %d pending, latest=%s)", id, report.AppliedMigrations, report.PendingMigrations, report.LatestMigration))
		} else {
			unhealthy++
			c.Line(fmt.Sprintf("%s: unreachable (%s)", id, report.Error))
		}
	}
	if unhealthy > 0 {
		return console.Exit(1)
	}
	return nil
}

// --- tenant-core:migrate ---

type migrateCommand struct {
	manager *Manager
	force   bool
}

func (cmd *migrateCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&cmd.force, "force", false, "Run in production without asking")
}

func (*migrateCommand) Name() string { return "tenant-core:migrate" }
func (*migrateCommand) Description() string {
	return "Apply pending migrations to selected tenants, or all active tenants"
}

func (*migrateCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Optional tenant IDs to migrate", Many: true},
	}
}

func (cmd *migrateCommand) Run(ctx context.Context, c *console.Console) error {
	if cfg := safeAppConfig(ctx); cfg != nil && cfg.App.Env == config.Production {
		if err := confirm(ctx, c, cmd.force, "The application is in production. Migrate tenant databases?"); err != nil {
			return err
		}
	}
	ids := c.Args
	if len(ids) == 0 {
		tenants, err := cmd.manager.List(ctx, WithStatus(StatusActive))
		if err != nil {
			return err
		}
		ids = make([]string, 0, len(tenants))
		for _, t := range tenants {
			ids = append(ids, t.ID)
		}
	}

	for _, id := range ids {
		applied, err := cmd.manager.Migrate(ctx, id)
		if err != nil {
			return fmt.Errorf("migrate tenant %q: %w", id, err)
		}
		c.Line(fmt.Sprintf("%s: %d applied", id, applied))
	}
	return nil
}

// --- tenant-core:migrate-fresh ---

type migrateFreshCommand struct {
	manager *Manager
	force   bool
}

func (cmd *migrateFreshCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&cmd.force, "force", false, "Drop the tenant's tables without asking")
}

func (*migrateFreshCommand) Name() string { return "tenant-core:migrate-fresh" }
func (*migrateFreshCommand) Description() string {
	return "Drop all tables in a tenant database/schema and re-run migrations"
}

func (*migrateFreshCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Tenant identifier", Required: true},
	}
}

func (cmd *migrateFreshCommand) Run(ctx context.Context, c *console.Console) error {
	if err := confirm(ctx, c, cmd.force, fmt.Sprintf("Drop every table of tenant %q and run its migrations again?", c.Args[0])); err != nil {
		return err
	}
	applied, err := cmd.manager.MigrateFresh(ctx, c.Args[0])
	if err != nil {
		return err
	}
	c.Infof("%s: fresh (%d applied)", c.Args[0], applied)
	return nil
}

// --- tenant-core:seed ---

type seedCommand struct {
	manager *Manager
	seeder  string
}

func (*seedCommand) Name() string { return "tenant-core:seed" }
func (*seedCommand) Description() string {
	return "Run a registered tenant seeder on selected or all active tenants"
}

func (cmd *seedCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.seeder, "seeder", "", "Named `seeder` in Config.Seeders")
}

func (*seedCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Optional tenant IDs to seed", Many: true},
	}
}

func (cmd *seedCommand) Run(ctx context.Context, c *console.Console) error {
	if len(c.Args) == 0 {
		if err := cmd.manager.SeedAll(ctx, cmd.seeder); err != nil {
			return err
		}
		c.Infof("all active tenants seeded")
		return nil
	}

	for _, id := range c.Args {
		if err := cmd.manager.Seed(ctx, id, cmd.seeder); err != nil {
			return fmt.Errorf("seed tenant %q: %w", id, err)
		}
		c.Infof("%s: seeded", id)
	}
	return nil
}

// --- tenant-core:suspend & tenant-core:activate ---

type suspendCommand struct{ manager *Manager }

func (*suspendCommand) Name() string { return "tenant-core:suspend" }
func (*suspendCommand) Description() string {
	return "Suspend an active tenant so requests receive 403 Forbidden"
}
func (*suspendCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "ID", Description: "Tenant identifier", Required: true}}
}
func (cmd *suspendCommand) Run(ctx context.Context, c *console.Console) error {
	if err := cmd.manager.Suspend(ctx, c.Args[0]); err != nil {
		return err
	}
	c.Infof("%s: suspended", c.Args[0])
	return nil
}

type activateCommand struct{ manager *Manager }

func (*activateCommand) Name() string        { return "tenant-core:activate" }
func (*activateCommand) Description() string { return "Reactivate a suspended tenant" }
func (*activateCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "ID", Description: "Tenant identifier", Required: true}}
}
func (cmd *activateCommand) Run(ctx context.Context, c *console.Console) error {
	if err := cmd.manager.Activate(ctx, c.Args[0]); err != nil {
		return err
	}
	c.Infof("%s: active", c.Args[0])
	return nil
}

// --- tenant-core:delete ---

type deleteCommand struct {
	manager *Manager
	force   bool
}

func (cmd *deleteCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&cmd.force, "force", false, "Delete without asking")
}

func (*deleteCommand) Name() string { return "tenant-core:delete" }
func (*deleteCommand) Description() string {
	return "Delete a tenant (by ID or exact name) and deprovision its resources"
}

func (*deleteCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "TENANT", Description: "Tenant ID or exact company name", Required: true},
	}
}

func (cmd *deleteCommand) Run(ctx context.Context, c *console.Console) error {
	tenant, err := cmd.manager.FindByIDOrName(ctx, c.Args[0])
	if err != nil {
		return err
	}
	if err := confirm(ctx, c, cmd.force, fmt.Sprintf("Delete tenant %q (%s) and its data?", tenant.ID, tenant.Name)); err != nil {
		return err
	}
	if err := cmd.manager.Delete(ctx, tenant.ID); err != nil {
		return err
	}
	c.Infof("%s: deleted", tenant.ID)
	return nil
}

// --- Domain CLI Commands ---

type domainAddCommand struct {
	manager *Manager
	primary bool
}

func (*domainAddCommand) Name() string { return "tenant-core:domain:add" }
func (*domainAddCommand) Description() string {
	return "Assign a verified domain to a tenant (use the site package for customer domains)"
}

func (cmd *domainAddCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&cmd.primary, "primary", false, "Set as the tenant's primary domain")
}

func (*domainAddCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "ID", Description: "Tenant identifier", Required: true},
		{Name: "DOMAIN", Description: "Hostname to assign", Required: true},
	}
}

func (cmd *domainAddCommand) Run(ctx context.Context, c *console.Console) error {
	domain, err := cmd.manager.AddDomain(ctx, c.Args[0], c.Args[1], cmd.primary)
	if err != nil {
		return err
	}
	c.Infof("%s -> %s", domain.Host, domain.TenantID)
	return nil
}

type domainRemoveCommand struct {
	manager *Manager
}

func (*domainRemoveCommand) Name() string        { return "tenant-core:domain:remove" }
func (*domainRemoveCommand) Description() string { return "Unassign a domain from its tenant" }

func (*domainRemoveCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "DOMAIN", Description: "Hostname to remove", Required: true},
	}
}

func (cmd *domainRemoveCommand) Run(ctx context.Context, c *console.Console) error {
	if err := cmd.manager.RemoveDomain(ctx, c.Args[0]); err != nil {
		return err
	}
	c.Infof("%s: removed", c.Args[0])
	return nil
}

// --- tenant-core:sessions:prune ---

type pruneSessionsCommand struct {
	manager *Manager
}

func (*pruneSessionsCommand) Name() string { return "tenant-core:sessions:prune" }
func (*pruneSessionsCommand) Description() string {
	return "Delete expired browser sessions across tenant stores"
}

func (cmd *pruneSessionsCommand) Run(ctx context.Context, c *console.Console) error {
	if err := cmd.manager.PruneSessions(ctx); err != nil {
		return err
	}
	c.Infof("sessions pruned")
	return nil
}

// confirm asks question unless force is set, and stops the command with exit
// status 1 when the answer is no. Without a terminal (or with -n) the answer
// is no, so unattended runs must pass --force.
func confirm(ctx context.Context, c *console.Console, force bool, question string) error {
	if force {
		return nil
	}
	ok, err := c.Confirm(ctx, question, false)
	if err != nil {
		return err
	}
	if !ok {
		c.Warn("Cancelled.")
		return console.Exit(1)
	}
	return nil
}
