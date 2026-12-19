-- The models a client made in the web UI may use: its include and exclude patterns, <backend>/<model> globs, as JSON
-- arrays; NULL is no list. Clients kept before this migration get NULL in both: no restriction, as they had.
ALTER TABLE clients ADD COLUMN models_include TEXT;
ALTER TABLE clients ADD COLUMN models_exclude TEXT;
