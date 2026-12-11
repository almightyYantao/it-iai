ALTER TABLE projects
    DROP COLUMN IF EXISTS last_request_at,
    DROP COLUMN IF EXISTS woken_at,
    DROP COLUMN IF EXISTS slept_at,
    DROP COLUMN IF EXISTS idle_warned_at,
    DROP COLUMN IF EXISTS idle_exempt;
