UPDATE project_path_rules SET mode = 'token' WHERE mode = 'token_body';
ALTER TABLE project_path_rules DROP CONSTRAINT IF EXISTS project_path_rules_mode_check;
ALTER TABLE project_path_rules ADD CONSTRAINT project_path_rules_mode_check CHECK (mode IN ('no_auth', 'token'));
