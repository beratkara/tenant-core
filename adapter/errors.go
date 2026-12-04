package adapter

import (
	"errors"
	"fmt"
	"regexp"
)

var (
	// ErrUnsupported indicates that an engine cannot perform the requested
	// operation (such as SeparateSchema on SQL Server or session RLS on
	// SQLite), so tenant-core refuses instead of silently not isolating
	// tenants.
	ErrUnsupported = errors.New("tenant-core: operation not supported by this database engine")

	// ErrInvalidIdentifier indicates that a SQL schema, table, column, or role
	// name contains characters that are unsafe to embed in SQL.
	ErrInvalidIdentifier = errors.New("tenant-core: invalid SQL identifier")
)

var identifierPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

// ValidateIdentifier checks whether name is a safe unquoted SQL identifier
// for a schema, table, column, or role.
func ValidateIdentifier(name string) error {
	if !identifierPattern.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidIdentifier, name)
	}
	return nil
}
