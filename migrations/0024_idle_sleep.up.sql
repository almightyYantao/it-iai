-- Idle sleep: projects with no activity for N days are scaled to zero and
-- their owner is told. Policy (enabled / days / warn days) lives in
-- system_config under idle.*.
ALTER TABLE projects
    -- Last time Traefik counted a request for this project.
    ADD COLUMN IF NOT EXISTS last_request_at timestamptz,
    -- Last time someone woke it (button or API); counts as activity.
    ADD COLUMN IF NOT EXISTS woken_at        timestamptz,
    -- Set while the Deployment is scaled to zero by the sweeper.
    ADD COLUMN IF NOT EXISTS slept_at        timestamptz,
    -- When the "will sleep soon" notice went out; cleared by new activity.
    ADD COLUMN IF NOT EXISTS idle_warned_at  timestamptz,
    -- Never put to sleep (background workers with no HTTP traffic). Admin only.
    ADD COLUMN IF NOT EXISTS idle_exempt     boolean NOT NULL DEFAULT false;
