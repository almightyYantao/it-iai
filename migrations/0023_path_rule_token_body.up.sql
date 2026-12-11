-- token_body: like token, but the token may also arrive in the JSON request
-- body at header.token (Meegle webhooks can't set request headers). Traefik
-- forwards the body to the verifier via the iai-api-token-verify-body
-- middleware (forwardBody, 1 MiB cap).
ALTER TABLE project_path_rules DROP CONSTRAINT IF EXISTS project_path_rules_mode_check;
ALTER TABLE project_path_rules ADD CONSTRAINT project_path_rules_mode_check
    CHECK (mode IN ('no_auth', 'token', 'token_body'));
