-- +goose Up
-- What a generation's apply did, in words: which steps applied and which
-- failed (M5.1). Additive; existing rows keep an empty result.
ALTER TABLE generation ADD COLUMN result TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE generation DROP COLUMN result;
