-- +goose Up
ALTER TABLE movie_credits ADD COLUMN manual_order INTEGER;

-- +goose Down
ALTER TABLE movie_credits DROP COLUMN manual_order;
