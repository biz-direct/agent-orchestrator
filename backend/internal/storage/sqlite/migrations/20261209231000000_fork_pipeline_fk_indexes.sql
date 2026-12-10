-- +goose Up
-- Deleting a project or a pipeline run looks these foreign keys up; without an
-- index each delete scans the whole table.
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_project ON pipeline_runs(project_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_review_links_run ON pipeline_review_links(run_id);

-- +goose Down
DROP INDEX IF EXISTS idx_pipeline_review_links_run;
DROP INDEX IF EXISTS idx_pipeline_runs_project;
