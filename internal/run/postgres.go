package run

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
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

	// BeginFunc commits if the function returns nil and rolls back on an
	// error or panic. Every query inside must go through tx: s.pool would
	// take another connection, outside the transaction.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return insertRun(ctx, tx, id, &r)
	})
	if err != nil {
		return Run{}, createError(id, err)
	}
	return created(r), nil
}

// CreateFromDelivery creates the run for a delivery at most once, see
// Store.CreateFromDelivery.
//
// The delivery's primary key does the deduplication. The delivery row is
// claimed first, in the same transaction as the run: a concurrent call with
// the same ID blocks on that row until this transaction ends. On commit its
// INSERT conflicts and it reads our run; on rollback its INSERT goes through
// and it creates the run itself. That's also why a failed create doesn't
// keep the delivery claimed.
func (s *PostgresStore) CreateFromDelivery(ctx context.Context, d Delivery, r Run) (Run, bool, error) {
	if d.ID == "" {
		return Run{}, false, fmt.Errorf("%w: empty id", ErrInvalidDelivery)
	}
	id, err := uuid.Parse(r.ID)
	if err != nil {
		return Run{}, false, fmt.Errorf("%w %q: %w", ErrInvalidID, r.ID, err)
	}

	const qClaim = `
    INSERT INTO webhook_deliveries (delivery_id, event, action)
    VALUES ($1, $2, $3)
    ON CONFLICT (delivery_id) DO NOTHING
    RETURNING delivery_id`
	// run_id is set after the run exists: the FK is checked per statement.
	const qLink = "UPDATE webhook_deliveries SET run_id = $2 WHERE delivery_id = $1"
	// A new statement, so in READ COMMITTED it sees the row the other
	// transaction committed while our INSERT waited.
	const qSeen = "SELECT run_id FROM webhook_deliveries WHERE delivery_id = $1"

	// NULL for events without an action, as the column allows.
	action := pgtype.Text{String: d.Action, Valid: d.Action != ""}
	var seenRunID *uuid.UUID
	isNew := false

	// Every query through tx, see Create.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var claimed string
		err := tx.QueryRow(ctx, qClaim, d.ID, d.Event, action).Scan(&claimed)
		if errors.Is(err, pgx.ErrNoRows) {
			// DO NOTHING returns no row: the delivery is already stored.
			return tx.QueryRow(ctx, qSeen, d.ID).Scan(&seenRunID)
		}
		if err != nil {
			return err
		}
		if err := insertRun(ctx, tx, id, &r); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, qLink, d.ID, id); err != nil {
			return err
		}
		isNew = true
		return nil
	})
	if err != nil {
		return Run{}, false, createError(id, err)
	}
	if isNew {
		return created(r), true, nil
	}

	// run_id is NULL if the run was deleted (ON DELETE SET NULL).
	if seenRunID == nil {
		return Run{}, false, fmt.Errorf("delivery %s: its run was deleted: %w", d.ID, ErrNotFound)
	}
	// Committed before our SELECT saw it, so a plain read finds it.
	existing, err := s.GetByID(ctx, seenRunID.String())
	if err != nil {
		return Run{}, false, fmt.Errorf("delivery %s: %w", d.ID, err)
	}
	return existing, false, nil
}

// Transition moves a run from one status to another if it's still in the
// first, see Store.Transition.
//
// The status check is the WHERE clause of the UPDATE itself, not a SELECT
// before it: a concurrent UPDATE of the same row waits for ours to commit,
// then rechecks WHERE against the new row, sees another status and updates
// nothing. Read, check and write as separate queries would let both pass.
func (s *PostgresStore) Transition(ctx context.Context, id string, from, to Status) error {
	if !CanTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return ErrNotFound
	}

	// $3 is text everywhere: as run_status in SET and text in CASE, Postgres
	// would deduce two types for one parameter. text -> run_status is an
	// assignment cast, so SET accepts it. Timestamps keep the CHECKs on
	// runs true: started_at on entering running (and cleared on a requeue,
	// the next attempt starts over), finished_at on entering a terminal
	// status.
	const q = `
    UPDATE runs
    SET status      = $3::text,
        updated_at  = now(),
        started_at  = CASE $3::text WHEN 'running' THEN now()
                                    WHEN 'queued'  THEN NULL
                                    ELSE started_at END,
        finished_at = CASE WHEN $4::bool THEN now() END,
        attempt     = CASE WHEN $2::text = 'running' AND $3::text = 'queued'
                           THEN attempt + 1 ELSE attempt END
    WHERE id = $1 AND status = $2::text`
	tag, err := s.pool.Exec(ctx, q, uid, from, to, to.Terminal())
	if err != nil {
		return fmt.Errorf("transition run %s %s -> %s: %w", id, from, to, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}

	// Nothing updated: no such run, or it isn't in from. This read is only
	// for the error: the status may have changed again since the UPDATE.
	var current Status
	err = s.pool.QueryRow(ctx, "SELECT status FROM runs WHERE id = $1", uid).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("transition run %s: read status: %w", id, err)
	}
	return fmt.Errorf("%w: run %s is %s, not %s", ErrStatusConflict, id, current, from)
}

// insertRun inserts r and its checks in tx and sets r.ID and r.CreatedAt to
// the stored values.
func insertRun(ctx context.Context, tx pgx.Tx, id uuid.UUID, r *Run) error {
	const qRun = `
    INSERT INTO runs (id, repo, commit_sha, status, created_at)
    VALUES ($1, $2, $3, $4, $5)
    RETURNING id, created_at`
	const qCheck = "INSERT INTO checks (run_id, name, status) VALUES ($1, $2, $3)"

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
}

// createError maps unique violations from insertRun to the Store errors.
func createError(id uuid.UUID, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "runs_pkey":
			return fmt.Errorf("%w: %s", ErrAlreadyExists, id)
		case "checks_run_id_name_key":
			return fmt.Errorf("%w: %s", ErrDuplicateCheck, pgErr.Detail)
		}
	}
	return fmt.Errorf("create run %s: %w", id, err)
}

// created returns r as Create hands it out: UTC, Checks never nil and not
// the caller's backing array.
func created(r Run) Run {
	r.CreatedAt = r.CreatedAt.UTC()
	r.Checks = append([]Check{}, r.Checks...)
	return r
}
