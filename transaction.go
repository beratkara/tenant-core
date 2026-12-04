package tenantcore

import (
	"context"

	"go.laravel.com/db"
)

// Transactions
//
// Every function here runs on the current tenant's connection (its own
// database, its own schema, or the shared database in SharedSchema mode) and
// returns ErrNoTenant outside a tenant. They wrap go.laravel.com/db, so the
// framework's rules hold:
//
//   - fn returning nil commits; an error or a panic rolls back (a panic is
//     re-raised after the rollback).
//   - A transaction inside another becomes a savepoint: its failure rolls
//     back only its own writes and the outer transaction carries on.
//   - [AfterCommit] work waits for the outermost commit and is dropped on
//     rollback.
//   - Inside a transaction the tenant cannot change: Manager.Run with another
//     tenant returns ErrTransactionSwitch.

// tenantConn returns ctx bound to the current tenant's connection, joining a
// transaction ctx already carries on it.
func tenantConn(ctx context.Context) (context.Context, error) {
	scope, ok := activeScope(ctx)
	if !ok {
		return nil, ErrNoTenant
	}
	if scope.conn == nil {
		return ctx, nil
	}
	return scope.conn.Within(ctx).Context(ctx), nil
}

// Transaction runs fn in a transaction on the current tenant's database.
//
//	err := tenantcore.Transaction(ctx, func(ctx context.Context) error {
//		if err := tenantcore.Create(ctx, &order); err != nil {
//			return err // rolls back
//		}
//		return tenantcore.Create(ctx, &invoice)
//	})
func Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, err := tenantConn(ctx)
	if err != nil {
		return err
	}
	return db.Transaction(ctx, fn)
}

// TransactionValue runs fn like [Transaction] and returns its value once the
// transaction commits, or the zero value and the error.
func TransactionValue[T any](ctx context.Context, fn func(ctx context.Context) (T, error)) (T, error) {
	ctx, err := tenantConn(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	return db.TransactionValue(ctx, fn)
}

// TransactionWithAttempts runs fn like [Transaction] and retries the whole
// transaction up to attempts times when the database reports a deadlock or a
// lock timeout. Inside another transaction it runs once, as a savepoint.
func TransactionWithAttempts(ctx context.Context, attempts int, fn func(ctx context.Context) error) error {
	ctx, err := tenantConn(ctx)
	if err != nil {
		return err
	}
	return db.TransactionWithAttempts(ctx, attempts, fn)
}

// Tx is a manually managed tenant transaction from [Begin]. Run queries with
// Context, then call exactly one of Commit or Rollback. Rollback after Commit
// is a no-op, so it is safe to defer:
//
//	tx, err := tenantcore.Begin(ctx)
//	if err != nil {
//		return err
//	}
//	defer tx.Rollback()
//	if err := tenantcore.Create(tx.Context(), &order); err != nil {
//		return err
//	}
//	return tx.Commit()
type Tx struct {
	conn *db.DB
	ctx  context.Context
	done bool
}

// Begin starts a transaction on the current tenant's database. Inside an
// existing transaction it starts a savepoint.
func Begin(ctx context.Context) (*Tx, error) {
	ctx, err := tenantConn(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := db.From(ctx).Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &Tx{conn: conn, ctx: conn.Context(ctx)}, nil
}

// Context returns the context that runs queries inside the transaction. It
// keeps the tenant scope.
func (tx *Tx) Context() context.Context { return tx.ctx }

// Commit commits the transaction (or releases the savepoint) and runs its
// AfterCommit work.
func (tx *Tx) Commit() error {
	if tx.done {
		return db.ErrTransactionEnded
	}
	tx.done = true
	return tx.conn.Commit(tx.ctx)
}

// Rollback rolls the transaction (or savepoint) back and discards its
// AfterCommit work. After Commit or Rollback it does nothing.
func (tx *Tx) Rollback() error {
	if tx.done {
		return nil
	}
	tx.done = true
	return tx.conn.Rollback(tx.ctx)
}

// AfterCommit runs fn once the outermost transaction carried by ctx commits,
// with ctx outside the transaction, or at once when ctx is not in one. A
// rollback discards it. Use it for work with side effects outside the
// database: queued jobs, mail, cache invalidation.
func AfterCommit(ctx context.Context, fn func(ctx context.Context) error) error {
	return db.AfterCommit(ctx, fn)
}

// CentralTransaction runs fn in a transaction on the central database, the
// one holding the tenant catalogue, from inside or outside a tenant.
func CentralTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return db.Transaction(centralWriter(ctx), fn)
}

// RunInTransaction enters tenant id and runs fn in one transaction on its
// database: fn's writes all commit together or all roll back.
func (m *Manager) RunInTransaction(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	return m.Run(ctx, id, func(tenantCtx context.Context) error {
		return Transaction(tenantCtx, fn)
	})
}
