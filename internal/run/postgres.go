package run

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ Store = (*PostgresStore)(nil)

// PostgresStore keeps runs in PostgreSQL. It's safe for concurrent use.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore returns a PostgresStore that uses pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// GetByID returns the run with the given ID and its checks, or ErrNotFound.
func (s *PostgresStore) GetByID(ctx context.Context, id string) (Run, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return Run{}, ErrNotFound
	}

	r := Run{}
	const q = "SELECT id, repo, commit_sha, status, created_at FROM runs WHERE id = $1"
	err = s.pool.QueryRow(ctx, q, uid).Scan(&r.ID, &r.Repo, &r.Commit, &r.Status, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, fmt.Errorf("get run %s: %w", id, err)
	}
	r.CreatedAt = r.CreatedAt.UTC()

	// A second query outside a transaction is fine for now: checks are
	// written in the same transaction as the run and never change after.
	// Identity ids grow in insertion order, so ORDER BY id keeps the order
	// the checks were created in.
	const qChecks = "SELECT name, status FROM checks WHERE run_id = $1 ORDER BY id"
	rows, err := s.pool.Query(ctx, qChecks, uid)
	if err != nil {
		return Run{}, fmt.Errorf("get checks of run %s: %w", id, err)
	}
	// CollectRows closes rows and returns []Check{}, not nil, for no rows.
	r.Checks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Check])
	if err != nil {
		return Run{}, fmt.Errorf("get checks of run %s: %w", id, err)
	}

	return r, nil
}

// Create stores a new run and its checks in one transaction, see
// Store.Create.
func (s *PostgresStore) Create(ctx context.Context, r Run) (Run, error) {
	id, err := uuid.Parse(r.ID)
	if err != nil {
		return Run{}, fmt.Errorf("%w %q: %w", ErrInvalidID, r.ID, err)
	}

	const qRun = `
    INSERT INTO runs (id, repo, commit_sha, status, created_at)
    VALUES ($1, $2, $3, $4, $5)
    RETURNING id, created_at`
	const qCheck = "INSERT INTO checks (run_id, name, status) VALUES ($1, $2, $3)"

	// BeginFunc commits if the function returns nil and rolls back on an
	// error or panic. Every query inside must go through tx: s.pool would
	// take another connection, outside the transaction.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, qRun, id, r.Repo, r.Commit, r.Status, r.CreatedAt).Scan(&r.ID, &r.CreatedAt)
		if err != nil {
			return err
		}
		// One round trip per check. Fine for a handful; pgx.Batch if not.
		for _, c := range r.Checks {
			if _, err := tx.Exec(ctx, qCheck, id, c.Name, c.Status); err != nil {
				return err
			}
		}
		return nil
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "runs_pkey":
			return Run{}, fmt.Errorf("%w: %s", ErrAlreadyExists, id)
		case "checks_run_id_name_key":
			return Run{}, fmt.Errorf("%w: %s", ErrDuplicateCheck, pgErr.Detail)
		}
	}
	if err != nil {
		return Run{}, fmt.Errorf("create run %s: %w", id, err)
	}

	r.CreatedAt = r.CreatedAt.UTC()
	// Never nil, and not the caller's backing array.
	r.Checks = append([]Check{}, r.Checks...)
	return r, nil
}
