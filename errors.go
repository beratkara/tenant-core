package tenantcore

import (
	"errors"
	"net/http"

	"github.com/beratkara/tenant-core/adapter"
)

// Error is a tenant-core sentinel error. Its StatusCode method lets
// go.laravel.com/web render it with the right HTTP status when an application
// returns it through web.Fail, as the Laravel package guide recommends.
type Error struct {
	msg    string
	status int
}

func newError(msg string, status int) *Error {
	return &Error{msg: msg, status: status}
}

// NewError returns an *Error that renders with status. Packages that extend
// tenant-core use it for their own sentinels.
func NewError(msg string, status int) *Error {
	return newError(msg, status)
}

// Error returns the error message.
func (e *Error) Error() string { return e.msg }

// StatusCode returns the HTTP status the error renders with.
func (e *Error) StatusCode() int { return e.status }

// expected reports whether err is an expected tenant-core outcome (such as an
// unknown or suspended tenant) that must not be reported as a server fault.
func expected(err error) bool {
	for _, sentinel := range []error{
		ErrNotFound, ErrPending, ErrSuspended, ErrDomainNotFound,
		ErrUnverifiedDomain, ErrMembershipDenied, ErrCrossTenant, ErrNoTenant,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

var (
	// ErrNotFound indicates that no tenant or domain matched the lookup.
	// HTTP middleware translates this error into 404 Not Found.
	ErrNotFound = newError("tenant-core: unknown tenant", http.StatusNotFound)

	// ErrPending indicates that a tenant exists in the central catalogue
	// but has not finished provisioning yet. HTTP middleware translates
	// this error into 503 Service Unavailable.
	ErrPending = newError("tenant-core: tenant provisioning is incomplete", http.StatusServiceUnavailable)

	// ErrSuspended indicates that a tenant has been administratively
	// suspended. HTTP middleware translates this error into 403 Forbidden.
	ErrSuspended = newError("tenant-core: tenant is suspended", http.StatusForbidden)

	// ErrDomainTaken indicates that a domain is already assigned to a
	// different tenant in the central catalogue.
	ErrDomainTaken = newError("tenant-core: domain is already assigned", http.StatusConflict)

	// ErrDomainNotFound indicates that the specified domain is not
	// registered in the central catalogue.
	ErrDomainNotFound = newError("tenant-core: domain is not registered", http.StatusNotFound)

	// ErrUnverifiedDomain indicates that a custom domain has not yet passed
	// DNS TXT ownership verification.
	ErrUnverifiedDomain = newError("tenant-core: domain is not verified", http.StatusNotFound)

	// ErrNoTenant indicates that a tenant-scoped operation was invoked on
	// a context that has no active tenant.
	ErrNoTenant = newError("tenant-core: no active tenant in context", http.StatusNotFound)

	// ErrCrossTenant indicates that a model write, update, session check, or
	// delete attempted to touch data belonging to a different tenant.
	ErrCrossTenant = newError("tenant-core: cross-tenant data access denied", http.StatusForbidden)

	// ErrMembershipDenied indicates that the authenticated user is not a
	// member of the requested tenant. HTTP middleware returns 403 Forbidden.
	ErrMembershipDenied = newError("tenant-core: user does not belong to this tenant", http.StatusForbidden)

	// ErrTransactionSwitch indicates an attempt to switch tenant contexts
	// while a database transaction is already open.
	ErrTransactionSwitch = newError("tenant-core: cannot switch tenants inside an active transaction", http.StatusInternalServerError)

	// ErrPoolBusy indicates that the open pool limit (MaxPools) has been
	// reached and every open pool currently has in-flight work. HTTP
	// middleware translates this error into 503 Service Unavailable.
	ErrPoolBusy = newError("tenant-core: all database pools are in use", http.StatusServiceUnavailable)

	// ErrClosed indicates that Manager.Close has been called. HTTP
	// middleware translates this error into 503 Service Unavailable.
	ErrClosed = newError("tenant-core: manager is closed", http.StatusServiceUnavailable)

	// ErrInvalidID indicates that a tenant identifier does not satisfy the
	// safe naming format ([a-z0-9][a-z0-9_-]{0,62}).
	ErrInvalidID = newError("tenant-core: invalid tenant ID", http.StatusNotFound)

	// ErrInvalidHost indicates that a domain or HTTP Host header is malformed.
	ErrInvalidHost = newError("tenant-core: invalid hostname", http.StatusBadRequest)
)

// Errors from the adapter package, re-exported for errors.Is checks.
var (
	ErrUnsupported       = adapter.ErrUnsupported
	ErrInvalidIdentifier = adapter.ErrInvalidIdentifier
)
