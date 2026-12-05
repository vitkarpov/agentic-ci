-- +goose Up

-- Why the control plane ended a run itself, e.g. 'lease expired' (week 5,
-- day 1). NULL for runs that finished by their worker's report, and for runs
-- that aren't finished. Not in result: that's the worker's report, as sent.
ALTER TABLE runs ADD COLUMN reason text;

-- +goose Down
ALTER TABLE runs DROP COLUMN reason;
