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

// GetByID returns the run with the given ID, or ErrNotFound.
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

	return r, nil
}

// Create stores a new run, see Store.Create.
func (s *PostgresStore) Create(ctx context.Context, r Run) (Run, error) {
	id, err := uuid.Parse(r.ID)
	if err != nil {
		return Run{}, fmt.Errorf("%w %q: %w", ErrInvalidID, r.ID, err)
	}

	const q = `
    INSERT INTO runs (id, repo, commit_sha, status, created_at)
    VALUES ($1, $2, $3, $4, $5)
    RETURNING id, created_at`
	err = s.pool.QueryRow(ctx, q, id, r.Repo, r.Commit, r.Status, r.CreatedAt).Scan(&r.ID, &r.CreatedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "runs_pkey" {
		return Run{}, fmt.Errorf("%w: %s", ErrAlreadyExists, id)
	}
	if err != nil {
		return Run{}, fmt.Errorf("create run %s: %w", id, err)
	}
	r.CreatedAt = r.CreatedAt.UTC()
	return r, nil
}
