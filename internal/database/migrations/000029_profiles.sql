-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS profiles (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    source_dir TEXT NOT NULL DEFAULT '',
    destination_dir TEXT NOT NULL DEFAULT '',
    default_apply_plan TEXT,
    selected_scrapers TEXT NOT NULL DEFAULT '',
    overrides TEXT NOT NULL DEFAULT '{}',
    version INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME,
    updated_at DATETIME
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_profiles_slug ON profiles(slug);
CREATE INDEX IF NOT EXISTS idx_profiles_name ON profiles(name);

ALTER TABLE jobs ADD COLUMN profile_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_jobs_profile_id ON jobs(profile_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_jobs_profile_id;
ALTER TABLE jobs DROP COLUMN profile_id;
DROP INDEX IF EXISTS idx_profiles_name;
DROP INDEX IF EXISTS idx_profiles_slug;
DROP TABLE IF EXISTS profiles;
-- +goose StatementEnd
