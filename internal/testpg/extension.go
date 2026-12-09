// Package testpg prepares shared database objects for tests that use private schemas.
package testpg

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// EnsureTrigram keeps the database-wide extension outside disposable test schemas.
func EnsureTrigram(ctx context.Context, conn *pgx.Conn) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1071459321)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public`)
		return err
	})
}
