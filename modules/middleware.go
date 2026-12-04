package modules

import (
	"net/http"

	tenantcore "github.com/beratkara/tenant-core"
	"go.laravel.com/web"
)

// Require is route middleware that lets a request through only when the
// current tenant has Key active, answering 403 Forbidden otherwise. A route
// that never entered a tenant is refused too (fail closed).
//
//	routes.Middleware(modules.Require{Key: "fleet"}).Get("/fleet", fleet)
type Require struct {
	Key string
}

// Handle implements web.Middleware.
func (m Require) Handle(r *web.Request, next web.Next) *web.Response {
	tenantID, ok := tenantcore.Current(r)
	if !ok {
		return web.Abort(http.StatusForbidden)
	}
	active, err := From(r).Active(r, tenantID, m.Key)
	if err != nil {
		return web.Fail(err)
	}
	if !active {
		return web.Abort(http.StatusForbidden)
	}
	return next(r)
}
