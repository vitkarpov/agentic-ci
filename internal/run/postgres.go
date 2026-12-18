package run

import (
	"context"
	"errors"
	"fmt"
	"time"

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
	const q = `
    SELECT ` + runColumns + `, result
    FROM runs WHERE id = $1`
	err = s.pool.QueryRow(ctx, q, uid).Scan(append(r.scan(), &r.Result)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, fmt.Errorf("get run %s: %w", id, err)
	}
	r.CreatedAt = r.CreatedAt.UTC()

	if r.Checks, err = s.checks(ctx, uid); err != nil {
		return Run{}, err
	}
	return r, nil
}

// runColumns are the columns of a run that scan reads, in its order. Checks
// and the report are read apart: they're other tables or other queries.
const runColumns = "id, repo, commit_sha, status, created_at, attempt, COALESCE(failure_class, ''), COALESCE(reason, ''), COALESCE(pr_number, 0)"

// scan returns the destinations of runColumns.
func (r *Run) scan() []any {
	return []any{&r.ID, &r.Repo, &r.Commit, &r.Status, &r.CreatedAt, &r.Attempt, &r.Class, &r.Reason, &r.PR}
}

// checks returns the checks of a run in the order they were created.
//
// A query of its own, outside any transaction with the run's, is fine for
// now: checks are written in the same transaction as the run and never
// change after. Identity ids grow in insertion order, so ORDER BY id keeps
// the order the checks were created in.
func (s *PostgresStore) checks(ctx context.Context, runID uuid.UUID) ([]Check, error) {
	const q = "SELECT name, status FROM checks WHERE run_id = $1 ORDER BY id"
	rows, err := s.pool.Query(ctx, q, runID)
	if err != nil {
		return nil, fmt.Errorf("get checks of run %s: %w", runID, err)
	}
	// CollectRows closes rows and returns []Check{}, not nil, for no rows.
	checks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Check])
	if err != nil {
		return nil, fmt.Errorf("get checks of run %s: %w", runID, err)
	}
	return checks, nil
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
	// assignment cast, so SET accepts it. The lease is cleared: only Claim
	// leases a run, so a run Transition moved to running has none and isn't
	// the reaper's, and a stale one must not outlive a requeue. Timestamps
	// keep the CHECKs on runs true: started_at on entering running (and
	// cleared on a requeue, the next attempt starts over), finished_at on
	// entering a terminal status.
	const q = `
    UPDATE runs
    SET status      = $3::text,
        updated_at  = now(),
        lease_expires_at = NULL,
        not_before  = NULL,
        failure_class = CASE WHEN $3::text = 'succeeded' THEN NULL ELSE failure_class END,
        reason      = CASE WHEN $3::text = 'succeeded' THEN NULL ELSE reason END,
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

	return s.notIn(ctx, uid, from, -1)
}

// notIn explains why an UPDATE ... WHERE status = from of run uid updated
// nothing: there is no such run, ErrNotFound, or it isn't in from, or isn't
// on attempt (-1: any), ErrStatusConflict. This read is only for the error:
// the run may have changed again since the UPDATE.
func (s *PostgresStore) notIn(ctx context.Context, uid uuid.UUID, from Status, attempt int) error {
	var current Status
	var at int
	err := s.pool.QueryRow(ctx, "SELECT status, attempt FROM runs WHERE id = $1", uid).Scan(&current, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("run %s: read status: %w", uid, err)
	}
	if current == from && attempt >= 0 && at != attempt {
		return fmt.Errorf("%w: run %s is on attempt %d, not %d", ErrStatusConflict, uid, at, attempt)
	}
	return fmt.Errorf("%w: run %s is %s, not %s", ErrStatusConflict, uid, current, from)
}

// errNotRunning rolls back Finish's transaction when its UPDATE matched no
// running run.
var errNotRunning = errors.New("run not running")

// Finish moves a running run to its final status and records the outcome in
// one transaction, see Store.Finish.
//
// The UPDATE of the run goes first, with the same WHERE status = 'running'
// as Transition: a concurrent Finish or Transition waits for its row lock,
// then finds the run no longer running. So the checks are only replaced by
// the call that won.
func (s *PostgresStore) Finish(ctx context.Context, id string, o Outcome) error {
	if err := o.validate(); err != nil {
		return err
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return ErrNotFound
	}

	const qRun = `
    UPDATE runs
    SET status      = $2::text,
        updated_at  = now(),
        finished_at = now(),
        lease_expires_at = NULL,
        result      = $3,
        failure_class = $4,
        reason      = NULL
    WHERE id = $1 AND status = 'running' AND attempt = $5`
	const qDelete = "DELETE FROM checks WHERE run_id = $1"
	// finished_at only for a terminal check status, see the CHECK on checks.
	const qCheck = `
    INSERT INTO checks (run_id, name, status, finished_at)
    VALUES ($1, $2, $3, CASE WHEN $4::bool THEN now() END)`

	// A nil json.RawMessage must be NULL, not the JSON null.
	var result any
	if o.Result != nil {
		result = []byte(o.Result)
	}

	// NULL for a run that succeeded, not an empty class.
	var class *FailureClass
	if o.Class != "" {
		class = &o.Class
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, qRun, uid, o.Status, result, class, o.Attempt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errNotRunning
		}
		if o.Checks == nil {
			return nil
		}
		if _, err := tx.Exec(ctx, qDelete, uid); err != nil {
			return err
		}
		for _, c := range o.Checks {
			if _, err := tx.Exec(ctx, qCheck, uid, c.Name, c.Status, c.Status.Terminal()); err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errNotRunning):
		return s.notIn(ctx, uid, StatusRunning, o.Attempt)
	case err != nil:
		return fmt.Errorf("finish run %s: %w", id, err)
	}
	return nil
}

// Claim leases the oldest queued run, see Store.Claim.
//
// FOR UPDATE SKIP LOCKED in the subquery is what keeps concurrent claims
// apart. FOR UPDATE locks the run it picks, so no one else can update it
// until we commit; SKIP LOCKED makes the others pass over it to the next
// queued run instead of waiting for it. Without the lock both would pick the
// same id: the second UPDATE would wait for the first, then recheck only
// "id = <picked id>", which still holds, and claim the run again.
//
// The UPDATE is a statement of its own, so the lock lasts until it commits:
// claiming is one round trip, and a crash mid-claim leaves the run queued.
func (s *PostgresStore) Claim(ctx context.Context, d time.Duration) (Lease, bool, error) {
	if d <= 0 {
		return Lease{}, false, fmt.Errorf("%w: %s", ErrInvalidLease, d)
	}

	// The lease is counted from the database clock, now(), like started_at,
	// and like the reaper will compare it. Microseconds: interval can't
	// hold nanoseconds.
	const q = `
    UPDATE runs
    SET status           = 'running',
        updated_at       = now(),
        started_at       = now(),
        not_before       = NULL,
        lease_expires_at = now() + $1::bigint * interval '1 microsecond'
    WHERE id = (
        SELECT id FROM runs
        WHERE status = 'queued' AND (not_before IS NULL OR not_before <= now())
        ORDER BY created_at, id
        LIMIT 1
        FOR UPDATE SKIP LOCKED
    )
    RETURNING ` + runColumns + `, lease_expires_at`
	var l Lease
	r := &l.Run
	err := s.pool.QueryRow(ctx, q, d.Microseconds()).Scan(append(r.scan(), &l.Expires)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, fmt.Errorf("claim run: %w", err)
	}
	r.CreatedAt = r.CreatedAt.UTC()
	l.Expires = l.Expires.UTC()

	// After the commit: the run is already ours, and if reading its checks
	// fails, it stays running until the lease runs out and the reaper
	// times it out, like a worker that died right after claiming.
	if r.Checks, err = s.checks(ctx, uuid.MustParse(r.ID)); err != nil {
		return Lease{}, false, err
	}
	return l, true, nil
}

// Reap ends the attempts of running runs whose lease has expired, see
// Store.Reap.
//
// One UPDATE, no SELECT before it: its WHERE is the compare-and-swap. A
// concurrent Finish or Transition of the same run holds its row lock; ours
// waits, then rechecks WHERE against the new row, sees it's no longer
// running and skips it. And the other way round. The lease is compared with
// the database's now(), the clock Claim counted it on.
//
// Whether the run is retried is decided per row, in the same statement, by
// its attempt: no read of the attempt can go stale before the write.
//
// A NULL lease is never < now(), so a run started by Transition, which has no
// lease, isn't reaped. It goes through runs_running_lease_idx.
func (s *PostgresStore) Reap(ctx context.Context, p RetryPolicy) ([]Run, error) {
	const q = `
    UPDATE runs
    SET status           = CASE WHEN attempt + 1 < $2::int THEN 'queued' ELSE 'timed_out' END,
        attempt          = CASE WHEN attempt + 1 < $2::int THEN attempt + 1 ELSE attempt END,
        updated_at       = now(),
        started_at       = CASE WHEN attempt + 1 < $2::int THEN NULL ELSE started_at END,
        finished_at      = CASE WHEN attempt + 1 < $2::int THEN NULL ELSE now() END,
        not_before       = CASE WHEN attempt + 1 < $2::int
                                THEN now() + random() * least($4::bigint, $3::bigint * power(2, least(attempt, 30)))::bigint
                                          * interval '1 microsecond' END,
        lease_expires_at = NULL,
        failure_class    = 'infra_error',
        reason           = $1
    WHERE status = 'running' AND lease_expires_at < now()
    RETURNING ` + runColumns
	// A limit below the base would make the bound shrink: MaxBackoff's rule.
	base, limit := p.BaseDelay.Microseconds(), max(p.MaxDelay, p.BaseDelay).Microseconds()
	rows, err := s.pool.Query(ctx, q, ReasonLeaseExpired, p.MaxAttempts, base, limit)
	if err != nil {
		return nil, fmt.Errorf("reap runs: %w", err)
	}
	reaped, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) {
		var r Run
		err := row.Scan(r.scan()...)
		r.CreatedAt = r.CreatedAt.UTC()
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("reap runs: %w", err)
	}

	// After the commit, like in Claim: the runs are moved whether or not
	// their checks can be read, and a failure here must not hide that from
	// the caller, which reports them.
	for i := range reaped {
		if reaped[i].Checks, err = s.checks(ctx, uuid.MustParse(reaped[i].ID)); err != nil {
			return reaped, err
		}
	}
	return reaped, nil
}

// Fail ends a failed attempt of a run or queues the next, see Store.Fail.
//
// Same compare-and-swap as Reap, on the status and the attempt. Whether to
// retry is known before the statement: it depends on the failure and on the
// attempt the caller names, which the WHERE then insists on.
func (s *PostgresStore) Fail(ctx context.Context, id string, f Failure, p RetryPolicy) (Run, error) {
	if err := f.validate(); err != nil {
		return Run{}, err
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return Run{}, ErrNotFound
	}

	const q = `
    UPDATE runs
    SET status           = CASE WHEN $3::bool THEN 'queued' ELSE $4::text END,
        attempt          = CASE WHEN $3::bool THEN attempt + 1 ELSE attempt END,
        updated_at       = now(),
        started_at       = CASE WHEN $3::bool THEN NULL ELSE started_at END,
        finished_at      = CASE WHEN $3::bool THEN NULL ELSE now() END,
        not_before       = CASE WHEN $3::bool
                                THEN now() + random() * $5::bigint * interval '1 microsecond' END,
        lease_expires_at = NULL,
        failure_class    = $6,
        reason           = NULLIF($7, '')
    WHERE id = $1 AND status = 'running' AND attempt = $2
    RETURNING ` + runColumns
	retry := f.retries(p)
	var r Run
	err = s.pool.QueryRow(ctx, q, uid, f.Attempt, retry, f.Status,
		p.MaxBackoff(f.Attempt).Microseconds(), f.Class, f.Reason).Scan(r.scan()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, s.notIn(ctx, uid, StatusRunning, f.Attempt)
	}
	if err != nil {
		return Run{}, fmt.Errorf("fail run %s: %w", id, err)
	}
	r.CreatedAt = r.CreatedAt.UTC()
	if r.Checks, err = s.checks(ctx, uid); err != nil {
		return r, err
	}
	return r, nil
}

// cancelSet is what cancelling does to a run, shared by Cancel and Supersede;
// $1 is the reason. started_at stays: a run cancelled while queued never
// started, one cancelled while running did. The class of an earlier attempt's
// failure goes: the run didn't fail.
const cancelSet = `
    SET status           = 'cancelled',
        updated_at       = now(),
        finished_at      = now(),
        lease_expires_at = NULL,
        not_before       = NULL,
        failure_class    = NULL,
        reason           = $1`

// Cancel ends a run that hasn't ended, see Store.Cancel.
//
// One UPDATE whose WHERE is the compare-and-swap, as in Finish and Fail, only
// over two statuses: a run that goes from queued to running, or back, while
// the cancel is on its way is cancelled all the same, and one that ends first
// isn't. Two Transitions, queued -> cancelled and running -> cancelled, could
// both miss a run that moved between them.
func (s *PostgresStore) Cancel(ctx context.Context, id, reason string) (Run, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return Run{}, ErrNotFound
	}

	const q = `
    UPDATE runs` + cancelSet + `
    WHERE id = $2 AND status IN ('queued', 'running')
    RETURNING ` + runColumns
	var r Run
	err = s.pool.QueryRow(ctx, q, reason, uid).Scan(r.scan()...)
	if errors.Is(err, pgx.ErrNoRows) {
		var current Status
		err := s.pool.QueryRow(ctx, "SELECT status FROM runs WHERE id = $1", uid).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return Run{}, ErrNotFound
		}
		if err != nil {
			return Run{}, fmt.Errorf("run %s: read status: %w", uid, err)
		}
		return Run{}, fmt.Errorf("%w: run %s is already %s", ErrStatusConflict, uid, current)
	}
	if err != nil {
		return Run{}, fmt.Errorf("cancel run %s: %w", id, err)
	}
	r.CreatedAt = r.CreatedAt.UTC()
	if r.Checks, err = s.checks(ctx, uid); err != nil {
		return r, err
	}
	return r, nil
}

// Supersede cancels the older runs of by's pull request that haven't ended,
// see Store.Supersede. One UPDATE, like Reap: each row is its own
// compare-and-swap. The repo narrows it down through runs_repo_commit_idx.
func (s *PostgresStore) Supersede(ctx context.Context, by Run) ([]Run, error) {
	if by.PR == 0 {
		return nil, nil
	}
	uid, err := uuid.Parse(by.ID)
	if err != nil {
		return nil, fmt.Errorf("%w %q: %w", ErrInvalidID, by.ID, err)
	}

	const q = `
    UPDATE runs` + cancelSet + `
    WHERE repo = $2 AND pr_number = $3 AND status IN ('queued', 'running')
      AND id <> $5 AND (created_at, id) < ($4::timestamptz, $5::uuid)
    RETURNING ` + runColumns
	rows, err := s.pool.Query(ctx, q, SupersededBy(uid.String()), by.Repo, by.PR, by.CreatedAt, uid)
	if err != nil {
		return nil, fmt.Errorf("supersede runs: %w", err)
	}
	cancelled, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) {
		var r Run
		err := row.Scan(r.scan()...)
		r.CreatedAt = r.CreatedAt.UTC()
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("supersede runs: %w", err)
	}
	sortQueueOrder(cancelled)

	// After the commit, as in Reap: the runs are cancelled whether or not
	// their checks can be read, and the caller has Jobs to delete for them.
	for i := range cancelled {
		if cancelled[i].Checks, err = s.checks(ctx, uuid.MustParse(cancelled[i].ID)); err != nil {
			return cancelled, err
		}
	}
	return cancelled, nil
}

// insertRun inserts r and its checks in tx and sets r.ID and r.CreatedAt to
// the stored values.
func insertRun(ctx context.Context, tx pgx.Tx, id uuid.UUID, r *Run) error {
	const qRun = `
    INSERT INTO runs (id, repo, commit_sha, status, created_at, pr_number)
    VALUES ($1, $2, $3, $4, $5, NULLIF($6, 0))
    RETURNING id, created_at`
	const qCheck = "INSERT INTO checks (run_id, name, status) VALUES ($1, $2, $3)"

	err := tx.QueryRow(ctx, qRun, id, r.Repo, r.Commit, r.Status, r.CreatedAt, r.PR).Scan(&r.ID, &r.CreatedAt)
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
