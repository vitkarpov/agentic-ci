-- +goose Up

-- The pull request a run checks the head of (week 5, day 3): a new push to
-- the PR cancels its earlier runs, and (repo, pr_number) is how they're found.
-- NULL for a run that wasn't created for a pull request (POST /runs).
ALTER TABLE runs ADD COLUMN pr_number int;
ALTER TABLE runs ADD CONSTRAINT runs_pr_number_positive CHECK (pr_number > 0);

-- +goose Down
ALTER TABLE runs DROP CONSTRAINT runs_pr_number_positive;
ALTER TABLE runs DROP COLUMN pr_number;
