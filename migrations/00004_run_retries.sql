-- +goose Up

-- Why the last attempt of a run failed (week 5, day 2): what decides whether
-- it's tried again. NULL for a run that hasn't failed. 'infra_error' is the
-- only class that's retried. The free-text detail stays in reason.
ALTER TABLE runs ADD COLUMN failure_class text;
ALTER TABLE runs ADD CONSTRAINT runs_failure_class_valid CHECK (
    failure_class IN ('infra_error', 'test_failed', 'timeout')
);

-- A requeued run isn't claimable before this: its backoff. NULL when it has
-- none. Compared with the database's now(), like lease_expires_at.
ALTER TABLE runs ADD COLUMN not_before timestamptz;

-- +goose Down
ALTER TABLE runs DROP COLUMN not_before;
ALTER TABLE runs DROP CONSTRAINT runs_failure_class_valid;
ALTER TABLE runs DROP COLUMN failure_class;
