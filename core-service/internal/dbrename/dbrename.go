// Package dbrename converts an existing production database from Turkish
// names to English names in place, at server startup and BEFORE every
// migrator (identity, social, credit, jobs).
//
// Why a Go step and not a .sql migration: schema_migrations lives inside each
// schema (credit.schema_migrations), so the rename has to happen before the
// migrator looks at it. Otherwise the migrator would open an empty schema and
// replay every migration from 001.
//
// Every step is idempotent and runs in its own transaction: detect looks for
// the old objects, apply renames them and translates the values, and the
// step's versions map rewrites schema_migrations.version rows from the old
// file name to the new one in the same transaction. On a fresh database (or
// one that was already converted) nothing is detected and nothing happens.
//
// The step files necessarily contain the old Turkish names. They are the
// only files exempt from the legacy-name guard.
package dbrename

import (
	"context"
	"fmt"
	"hash/fnv"
	"log"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lockKey is the advisory lock key for "dbrename1". It is a hash because the
// name is longer than the 8 bytes the other modules pack into their keys.
var lockKey = func() int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("dbrename1"))
	return int64(h.Sum64())
}()

// defaultMigrationsTable is where versions are rewritten unless a step names
// another table.
const defaultMigrationsTable = "public.schema_migrations"

// step is one idempotent conversion.
type step struct {
	name   string
	detect func(ctx context.Context, tx pgx.Tx) (bool, error)
	apply  func(ctx context.Context, tx pgx.Tx) error
	// versions maps an old migration file name to its new name. It is applied
	// to migrationsTable after apply, in the same transaction.
	versions map[string]string
	// migrationsTable is the schema-qualified schema_migrations table as it
	// exists AFTER apply (e.g. "social.schema_migrations"). Empty means
	// public.schema_migrations.
	migrationsTable string
}

var registry []step

// register adds a step. Steps register from init() functions in their own
// files; Run executes them in registration order (Go initialises files in
// file-name order) followed by the client-id step. Steps must not depend on
// each other.
func register(s step) { registry = append(registry, s) }

// Run converts a legacy database. It takes its own advisory lock, so several
// pods starting together run it one after the other, and must be called
// before any Migrate. clientID is the configured OIDC client id; an empty
// value skips the client-id step.
func Run(ctx context.Context, pool *pgxpool.Pool, clientID string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("dbrename: could not get a connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		return fmt.Errorf("dbrename: could not acquire the lock: %w", err)
	}
	defer func() {
		if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey); err != nil {
			log.Printf("dbrename: could not release the lock: %v", err)
			// The session lock lives as long as the connection: close it so
			// the pool drops it (Release discards a closed connection).
			_ = conn.Conn().Close(context.Background())
		}
	}()

	steps := append(append([]step(nil), registry...), clientIDStep(clientID))
	for _, s := range steps {
		if err := runStep(ctx, conn, s); err != nil {
			return fmt.Errorf("dbrename: step %s: %w", s.name, err)
		}
	}
	return nil
}

func runStep(ctx context.Context, conn *pgxpool.Conn, s step) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit

	needed, err := s.detect(ctx, tx)
	if err != nil {
		return fmt.Errorf("detect: %w", err)
	}
	if !needed {
		return nil
	}
	if err := s.apply(ctx, tx); err != nil {
		return fmt.Errorf("apply: %w", err)
	}
	if err := applyVersions(ctx, tx, s); err != nil {
		return fmt.Errorf("versions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	log.Printf("dbrename: step %s applied", s.name)
	return nil
}

// applyVersions rewrites old migration file names. If both the old and the
// new row exist (a half-restored table), the old row is dropped.
func applyVersions(ctx context.Context, tx pgx.Tx, s step) error {
	if len(s.versions) == 0 {
		return nil
	}
	table := s.migrationsTable
	if table == "" {
		table = defaultMigrationsTable
	}
	exists, err := tableExists(ctx, tx, table)
	if err != nil || !exists {
		return err
	}
	for oldName, newName := range s.versions {
		if _, err := tx.Exec(ctx,
			`DELETE FROM `+table+` WHERE version = $1
			   AND EXISTS (SELECT 1 FROM `+table+` WHERE version = $2)`,
			oldName, newName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE `+table+` SET version = $2 WHERE version = $1`,
			oldName, newName); err != nil {
			return err
		}
	}
	return nil
}

// tableExists reports whether a schema-qualified relation exists.
func tableExists(ctx context.Context, tx pgx.Tx, qualified string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, qualified).Scan(&exists)
	return exists, err
}
