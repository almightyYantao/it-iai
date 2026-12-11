export type Visibility = "org" | "restricted" | "public";

export type ProjectStatus =
  | "created"
  | "running"
  | "stopped"
  | "error"
  | "sleeping"
  | "deleting";

export type DeploymentStatus =
  | "pending"
  | "queued"
  | "building"
  | "pushing"
  | "deploying"
  | "running"
  | "failed"
  | "superseded";

export interface Project {
  id: string;
  slug: string;
  name: string;
  owner_id: string;
  owner_email?: string;
  visibility: Visibility;
  status: ProjectStatus;
  url: string;
  // Empty array = no IP restriction. ONLY consulted when access_preset is
  // null/empty (custom mode). Each entry is a CIDR ("10.0.0.0/8") or
  // a bare IP (server normalises to /32 or /128 on save).
  allow_cidrs: string[];
  // Name of a row in cidr_presets. Non-empty = preset mode (the preset's
  // CIDR list wins; allow_cidrs above is ignored). Empty / null = custom mode.
  access_preset?: string | null;
  // When true the project's Ingress carries a cert-manager annotation +
  // tls: section, so cert-manager issues a per-host Let's Encrypt cert.
  // Off by default. Requires deploy/install-cert-manager.sh on the platform.
  tls_enabled: boolean;
  // Project-level API token. Prefix is the first ~16 chars of the plaintext
  // (e.g. "iai_api_xx12yy"), kept so owners can recognise which token a
  // teammate has pasted somewhere. Plaintext leaves the server exactly once
  // on regenerate. Both nullable: a project without a token has neither.
  api_token_prefix?: string | null;
  api_token_created_at?: string | null;
  created_at: string;
  last_pushed_at?: string | null;
  last_active_at?: string | null;
}

// Per-path-prefix auth override. Each rule replaces the project's default
// SSO gate for requests whose URL path starts with path_prefix.
export interface ProjectPathRule {
  id: string;
  project_id: string;
  path_prefix: string;
  mode: "no_auth" | "token" | "token_body";
  // External sources admitted for this prefix only (admin-set, token mode).
  allow_cidrs: string[];
  created_at: string;
  updated_at: string;
}

export interface CIDRPreset {
  name: string;        // slug
  label: string;       // human-readable
  description: string;
  cidrs: string[];
  is_system: boolean;  // public/internal are system — can't be deleted
  notes?: Record<string, string>; // cidr → human label
  project_count?: number;
  updated_at: string;
  updated_by?: string | null;
}

// Live pod placement returned alongside the project on GET /v1/projects/{slug}.
// Omitted when no pod is scheduled or the K8s API is unreachable.
export interface PodPlacement {
  node: string;
  pod: string;
  phase: string;
  ready: boolean;
  pod_ip?: string;
  host_ip?: string;
  started?: string;
  /** Why a not-ready pod isn't ready, e.g. "init container litestream-restore: CrashLoopBackOff". */
  problem?: string;
  terminating?: boolean;
}

export interface Deployment {
  id: string;
  project_id: string;
  trigger_type: string;
  triggered_by: string;
  status: DeploymentStatus;
  source_blob_key?: string;
  image_tag?: string;
  failure_reason?: string;
  created_at: string;
  queued_at?: string;
  build_started_at?: string;
  build_done_at?: string;
  deployed_at?: string;
}

export interface DeploymentEvent {
  id: number;
  deployment_id: string;
  phase: string;
  level: "info" | "warn" | "error";
  message: string;
  created_at: string;
}

export interface Whoami {
  kind: "user" | "token";
  email?: string;
  name?: string;
  admin?: boolean;
  token_id?: string;
  scopes?: string[];
  project_id?: string | null;
}

export interface Metrics {
  projects: { total: number; running: number; failed: number };
  deployments: { last_24h: number; in_flight: number; failed_last_24h: number };
}

export interface AuditEntry {
  id: string;
  actor_type: string;
  actor_id: string;
  actor_label: string; // accountable identity: email when resolvable, else token name, else actor_id
  actor_via?: string; // token the action came through, when that isn't already the label
  action: string;
  project_id?: string | null;
  metadata?: string;
  created_at: string;
}

export interface SystemSettings {
  kc: {
    issuer: string;
    jwks_url: string;
    audience: string;
    authorization_url: string;
    token_url: string;
    client_id: string;
    client_secret: string;     // "********" if a secret is configured, "" if empty
    redirect_url: string;
    auth_host: string;
    cookie_secret: string;     // same redaction sentinel as client_secret
    cookie_domain: string;
    brand_name: string;        // shown in user-facing copy via the {{brand}} placeholder
  };
  meta: Record<string, { has_override: boolean; updated_at?: string }>;
}

// Sent on PATCH /v1/admin/settings. Omit a field to leave it untouched.
// Empty string = clear the DB override and fall back to env default.
// Pass through the "********" placeholder = leave the secret unchanged.
export interface SystemSettingsPatch {
  kc: Partial<SystemSettings["kc"]>;
}

export interface AdminUser {
  id: string;
  email: string;
  name: string;
  is_admin: boolean;
  created_at: string;
  last_seen_at?: string | null;
}

export interface Collaborator {
  user_id: string;
  email: string;
  name: string;
  role: string;
  added_at: string;
}

export interface ProjectEnvEntry {
  key: string;
  updated_at: string;
  updated_by?: string | null;
  system: boolean; // true = platform-managed (e.g. auto-provisioned DATABASE_URL); UI hides Delete
}

export interface Domain {
  id: string;
  project_id: string;
  hostname: string;
  kind: string;     // "custom"
  verified: boolean;
  tls_secret?: string;
  created_at: string;
  verified_at?: string | null;
}

// Returned by GET /v1/projects/:slug/domains — splits the platform-issued
// subdomain (which the server computes, not a row in the domains table) from
// the user-added custom hostnames.
export interface DomainsResponse {
  default: { hostname: string; kind: "subdomain"; verified: boolean };
  custom: Domain[];
  // Hard cap from CP_MAX_CUSTOM_DOMAINS (default 1). Once custom.length
  // reaches max_custom, the server refuses new adds with limit_reached.
  max_custom: number;
}

// Paged response shape — every list endpoint returns this envelope now.
export interface Paged<T> {
  total: number;
  limit: number;
  offset: number;
  items: T[];
}

export type EgressMode = "off" | "observe" | "enforce";
export interface EgressProxyStatus {
  proxy: { ready?: boolean; phase: string; reason?: string; restarts?: number; started_at?: string; config_hash?: string; last_error?: string };
  modes: Record<string, number>;
  recent?: { allowed: number; denied: number };
  checked_at: string;
}

export interface EgressRule {
  id?: string;
  kind: "domain" | "endpoint";
  value: string; // domain (leading dot = include subdomains) or IP/CIDR
  port: number;
  note: string;
}

export interface Quota { cpu_request: string; mem_request: string; cpu_limit: string; mem_limit: string }
export interface IdleSettings { enabled: boolean; days: number; warn_days: number; tracking_since?: string }
export interface ProjectIdle {
  enabled: boolean; days: number; warn_days: number; tracking: boolean; exempt: boolean;
  last_activity: string; slept_at?: string | null; sleeps_at?: string; can_manage: boolean; can_admin: boolean;
}
