-- +goose Up
-- Seek directly to a project's latest operations without sorting its history.
CREATE INDEX op_timeline ON op (project_id, id);

-- +goose Down
DROP INDEX op_timeline;
