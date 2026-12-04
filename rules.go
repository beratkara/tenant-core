package tenantcore

import (
	"context"

	"go.laravel.com/model"
	"go.laravel.com/validation"
)

// Unique works like model.Unique but looks only at the current tenant's rows.
// In SharedSchema mode model.Unique sees every tenant's rows, so a value
// another tenant uses would count as taken:
//
//	rule.Field(&f.Number, rule.Required, tenantcore.Unique[models.Invoice]()),
//
// T must embed [Owned] when it lives in a SharedSchema table. Outside a tenant
// the rule fails the field.
func Unique[T any](column ...string) UniqueRule[T] {
	return UniqueRule[T]{inner: model.Unique[T](column...)}
}

// UniqueRule is the validation.Rule returned by [Unique].
type UniqueRule[T any] struct {
	inner model.UniqueRule[T]
}

// Ignore skips a row, such as the record being updated. It takes what
// model.UniqueRule.Ignore takes.
func (u UniqueRule[T]) Ignore(target any) UniqueRule[T] {
	u.inner = u.inner.Ignore(target)
	return u
}

// IgnoreCase compares text without regard to case.
func (u UniqueRule[T]) IgnoreCase() UniqueRule[T] {
	u.inner = u.inner.IgnoreCase()
	return u
}

// Where restricts the check to rows where column equals value.
func (u UniqueRule[T]) Where(column string, value any) UniqueRule[T] {
	u.inner = u.inner.Where(column, value)
	return u
}

// Message reports text when validation fails.
func (u UniqueRule[T]) Message(text string) UniqueRule[T] {
	u.inner = u.inner.Message(text)
	return u
}

// Validate implements validation.Rule.
func (u UniqueRule[T]) Validate(ctx context.Context, field validation.Field) error {
	scope, ok := activeScope(ctx)
	if !ok {
		return field.Fail("The :attribute has already been taken.")
	}
	inner := u.inner
	if scope.mode == ModeSharedSchema {
		inner = inner.Where(scope.tenantColumn, scope.tenant.ID)
	}
	return inner.Validate(ctx, field)
}

// Exists works like model.Exists but passes only values held by the current
// tenant's rows:
//
//	rule.Field(&f.CategoryID, rule.Required, tenantcore.Exists[models.Category]()),
//
// T must embed [Owned] when it lives in a SharedSchema table. Outside a tenant
// the rule fails the field.
func Exists[T any](column ...string) ExistsRule[T] {
	return ExistsRule[T]{inner: model.Exists[T](column...)}
}

// ExistsRule is the validation.Rule returned by [Exists].
type ExistsRule[T any] struct {
	inner model.ExistsRule[T]
}

// Where restricts the check to rows where column equals value.
func (e ExistsRule[T]) Where(column string, value any) ExistsRule[T] {
	e.inner = e.inner.Where(column, value)
	return e
}

// Message reports text when validation fails.
func (e ExistsRule[T]) Message(text string) ExistsRule[T] {
	e.inner = e.inner.Message(text)
	return e
}

// Validate implements validation.Rule.
func (e ExistsRule[T]) Validate(ctx context.Context, field validation.Field) error {
	scope, ok := activeScope(ctx)
	if !ok {
		return field.Fail("The selected :attribute is invalid.")
	}
	inner := e.inner
	if scope.mode == ModeSharedSchema {
		inner = inner.Where(scope.tenantColumn, scope.tenant.ID)
	}
	return inner.Validate(ctx, field)
}
