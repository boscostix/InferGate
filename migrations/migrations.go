// Package migrations applies the gateway schema before serving requests.
package migrations

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed 001_tenants.sql
var tenants string

func Apply(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Concurrent replicas serialize the version check and DDL in one transaction.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(720345816)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS infergate_migrations(version integer PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
		var done bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM infergate_migrations WHERE version=1)").Scan(&done); err != nil || done {
			return err
		}
		if _, err := tx.Exec(ctx, tenants); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO infergate_migrations(version) VALUES (1)")
		return err
	})
}
