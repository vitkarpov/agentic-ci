-- +goose Up

-- The worker's report of a finished run (week 3, day 4): every step with its
-- status, exit code and the tail of its output. jsonb, not columns: the
-- format is the worker's and will grow (week 7 feeds it to an agent), and
-- the checks table already holds what's queried. NULL until the run
-- finishes, and for runs that ended without a report.
ALTER TABLE runs ADD COLUMN result jsonb;

-- +goose Down
ALTER TABLE runs DROP COLUMN result;
