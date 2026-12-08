// A small typed client for the control plane API. The session cookie is
// sent by the browser; we add the CSRF token on anything that changes data.

export type Role = "owner" | "admin" | "analyst" | "viewer";

export interface User {
  id: string;
  email: string;
  name: string;
  superadmin: boolean;
  disabled: boolean;
  has_password: boolean;
  sso: boolean;
  created_at: string;
  last_login_at: string | null;
}

export interface Me {
  user: User;
  roles: Record<string, Role>;
  csrf_token: string;
  expires_at: string;
}

export interface AuthConfig {
  password: boolean;
  sso: boolean;
  sso_label?: string;
}

export interface Tenant {
  id: string;
  name: string;
  hosts: string[];
  upstream: string;
  disabled: boolean;
  policy_version: number;
  created_at: string;
  updated_at: string;
  role?: Role;
}

export interface Revision {
  version: number;
  author: string;
  created_at: string;
}

export interface Member {
  user_id: string;
  email: string;
  name: string;
  role: Role;
}

export interface ApiKey {
  id: string;
  tenant_id: string;
  name: string;
  prefix: string;
  role: Role;
  created_by: string;
  created_at: string;
  expires_at: string | null;
  last_used_at: string | null;
  revoked_at: string | null;
}

export type AlertEvent = "client.flagged" | "chain.detected" | "canary.followed";
export type AlertFormat = "json" | "slack";

export interface Webhook {
  id: string;
  tenant_id: string;
  url: string;
  events: AlertEvent[];
  min_score: number;
  format: AlertFormat;
  disabled: boolean;
  created_by: string;
  created_at: string;
  // When a replaced secret stops signing, while one still does.
  old_secret_until?: string;
  last_delivery?: { at: string; ok: boolean; status: number; error?: string };
}

export interface WebhookInput {
  url?: string;
  events?: AlertEvent[];
  min_score?: number;
  format?: AlertFormat;
  disabled?: boolean;
}

export interface Delivery {
  id: number;
  at: string;
  event_id: string;
  event_type: string;
  status: number;
  attempts: number;
  error: string;
  duration_ms: number;
}

export interface PingResult {
  ok: boolean;
  status: number;
  attempts: number;
  error: string;
  duration_ms: number;
}

export interface CanaryHit {
  ts: string;
  client_id: string;
  ip: string;
  user_agent: string;
  path: string;
  action: string;
}

export interface AuditEntry {
  id: number;
  at: string;
  tenant_id: string | null;
  actor: string;
  action: string;
  target: string;
  details: Record<string, unknown>;
}

export interface Point {
  time: string;
  action: string;
  count: number;
}

export interface Overview {
  window: string;
  step: string;
  requests: number;
  clients: number;
  by_action: Record<string, number>;
  series: Point[];
  top_rules: { rule: string; action: string; count: number }[];
  monitored_rules: { rule: string; requests: number; clients: number }[];
  // Requests for records that exist only in fake data.
  canary_hits: number;
  latency_p50_ms: number;
  latency_p95_ms: number;
  latency_p99_ms: number;
}

export interface ClientSummary {
  client_id: string;
  ip: string;
  user_agent: string;
  requests: number;
  first_seen: string;
  last_seen: string;
  by_action: Record<string, number>;
  risk_score: number;
  peak_risk: number;
  reasons: string[];
}

// A chain is a group of addresses that handed one crawl on between them,
// the way a rotating botnet does.
export interface Chain {
  chain_id: string;
  clients: number;
  peak_risk: number;
  last_seen: string;
  members: { client_id: string; ip: string; risk_score: number }[];
}

// A cohort is every client sharing one exact fingerprint. Many addresses
// with few requests each is how a crawl through a proxy pool looks.
export interface Cohort {
  tls_hash: string;
  header_shape: string;
  user_agent: string;
  clients: number;
  addresses: number;
  requests: number;
  paths: number;
  peak_risk: number;
  acted_share: number;
  last_seen: string;
}

export interface ClientDetail extends ClientSummary {
  tls_hash: string;
  header_shape: string;
  contradictions: string[];
  events: {
    ts: string;
    method: string;
    path: string;
    action: string;
    rule: string;
    monitored_rule?: string;
    status: number;
    risk_score: number;
    rate_per_minute: number;
    duration_ms: number;
    bytes_out: number;
  }[];
  scores: { ts: string; score: number; reasons: string[] }[];
}

export interface Sighting {
  token: string;
  tenant_id: string;
  client_id: string;
  ip: string;
  route: string;
  first_seen: string;
}

// ApiError carries the status so callers can react to 401, 412 and so on.
export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

let csrfToken = "";
let onUnauthorized: () => void = () => {};

export function setCsrfToken(token: string) {
  csrfToken = token;
}

export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

interface RequestOptions {
  method?: string;
  body?: unknown;
  raw?: string;
  headers?: Record<string, string>;
}

// PolicyTest asks what a policy would do with one request. Leave policy
// out to test the live one.
export interface PolicyTest {
  policy?: unknown;
  request: {
    method?: string;
    path?: string;
    headers?: Record<string, string>;
    ip?: string;
    https?: boolean;
    requests_per_minute?: number;
    risk_score?: number;
    has_session?: boolean;
    client_age_seconds?: number;
    follows_canary?: boolean;
  };
}

export interface PolicyTestResult {
  action: string;
  rule: string;
  monitored_rule: string;
  over_limit: boolean;
  rate_limit_per_minute?: number;
  ip_rate_limit_per_minute?: number;
  contradictions: string[];
  policy_version: number;
}

export interface Response<T> {
  data: T;
  etag: string | null;
}

async function request<T>(path: string, opts: RequestOptions = {}): Promise<Response<T>> {
  const method = opts.method ?? "GET";
  const headers: Record<string, string> = { Accept: "application/json", ...opts.headers };
  if (method !== "GET") headers["X-CSRF-Token"] = csrfToken;
  let body: string | undefined;
  if (opts.raw !== undefined) {
    body = opts.raw;
    headers["Content-Type"] = "application/json";
  } else if (opts.body !== undefined) {
    body = JSON.stringify(opts.body);
    headers["Content-Type"] = "application/json";
  }
  const res = await fetch(path, { method, headers, body, credentials: "same-origin" });
  if (res.status === 401 && !path.startsWith("/v1/auth/")) onUnauthorized();
  if (!res.ok) {
    let msg = res.statusText;
    try {
      const j = (await res.json()) as { error?: string };
      if (j.error) msg = j.error;
    } catch {
      // Not JSON; keep the status text.
    }
    throw new ApiError(res.status, msg);
  }
  const data = res.status === 204 ? (undefined as T) : ((await res.json()) as T);
  return { data, etag: res.headers.get("ETag") };
}

async function get<T>(path: string): Promise<T> {
  return (await request<T>(path)).data;
}

const t = (tenant: string) => `/v1/tenants/${encodeURIComponent(tenant)}`;

export const api = {
  authConfig: () => get<AuthConfig>("/v1/auth/config"),
  me: () => get<Me>("/v1/auth/me"),
  login: async (email: string, password: string) =>
    (await request<Me>("/v1/auth/login", { method: "POST", body: { email, password } })).data,
  logout: () => request<void>("/v1/auth/logout", { method: "POST" }),
  changePassword: (current_password: string, new_password: string) =>
    request<void>("/v1/auth/password", { method: "POST", body: { current_password, new_password } }),

  tenants: () => get<Tenant[]>("/v1/tenants"),
  tenant: (id: string) => get<Tenant>(t(id)),
  createTenant: (body: { id: string; name: string; hosts: string[]; upstream: string; owner_email?: string }) =>
    request<Tenant>("/v1/tenants", { method: "POST", body }),
  updateTenant: (id: string, body: Partial<Pick<Tenant, "name" | "hosts" | "upstream" | "disabled">>) =>
    request<Tenant>(t(id), { method: "PATCH", body }),

  policy: (id: string) => request<Record<string, unknown>>(`${t(id)}/policy`),
  publishPolicy: (id: string, raw: string, etag: string | null) =>
    request<Record<string, unknown>>(`${t(id)}/policy`, {
      method: "PUT",
      raw,
      headers: etag ? { "If-Match": etag } : {},
    }),
  validatePolicy: async (id: string, raw: string) =>
    (await request<{ valid: boolean; errors: string[] }>(`${t(id)}/policy/validate`, { method: "POST", raw })).data,
  testPolicy: async (id: string, body: PolicyTest) =>
    (await request<PolicyTestResult>(`${t(id)}/policy/test`, { method: "POST", body })).data,
  policyHistory: (id: string) => get<Revision[]>(`${t(id)}/policy/history?limit=100`),
  policyVersion: (id: string, v: number) => get<Record<string, unknown>>(`${t(id)}/policy/versions/${v}`),
  rollback: (id: string, version: number) =>
    request<Record<string, unknown>>(`${t(id)}/policy/rollback`, { method: "POST", body: { version } }),

  members: (id: string) => get<Member[]>(`${t(id)}/members`),
  setMember: (id: string, body: { email: string; role: Role; name?: string; password?: string }) =>
    request<Member>(`${t(id)}/members`, { method: "PUT", body }),
  removeMember: (id: string, userId: string) =>
    request<void>(`${t(id)}/members/${encodeURIComponent(userId)}`, { method: "DELETE" }),

  keys: (id: string) => get<ApiKey[]>(`${t(id)}/keys`),
  createKey: async (id: string, body: { name: string; role: Role; expires_in?: string }) =>
    (await request<{ key: ApiKey; secret: string }>(`${t(id)}/keys`, { method: "POST", body })).data,
  revokeKey: (id: string, keyId: string) =>
    request<void>(`${t(id)}/keys/${encodeURIComponent(keyId)}`, { method: "DELETE" }),

  webhooks: (id: string) => get<Webhook[]>(`${t(id)}/webhooks`),
  createWebhook: async (id: string, body: WebhookInput) =>
    (await request<{ webhook: Webhook; secret: string }>(`${t(id)}/webhooks`, { method: "POST", body })).data,
  updateWebhook: (id: string, hook: string, body: WebhookInput) =>
    request<Webhook>(`${t(id)}/webhooks/${encodeURIComponent(hook)}`, { method: "PATCH", body }),
  deleteWebhook: (id: string, hook: string) =>
    request<void>(`${t(id)}/webhooks/${encodeURIComponent(hook)}`, { method: "DELETE" }),
  rotateWebhook: async (id: string, hook: string) =>
    (
      await request<{ secret: string; old_secret_until: string | null }>(`${t(id)}/webhooks/${encodeURIComponent(hook)}/rotate`, {
        method: "POST",
      })
    ).data,
  pingWebhook: async (id: string, hook: string) =>
    (await request<PingResult>(`${t(id)}/webhooks/${encodeURIComponent(hook)}/test`, { method: "POST" })).data,
  deliveries: (id: string, hook: string) =>
    get<Delivery[]>(`${t(id)}/webhooks/${encodeURIComponent(hook)}/deliveries?limit=20`),

  audit: (id: string, before?: number) => get<AuditEntry[]>(`${t(id)}/audit?limit=100${before ? `&before=${before}` : ""}`),
  // A plain link, so the browser streams the file straight to disk.
  auditExportURL: (id: string) => `${t(id)}/audit/export`,
  canary: (id: string, token: string) => get<Sighting>(`${t(id)}/canaries/${encodeURIComponent(token)}`),

  overview: (id: string, window: string) => get<Overview>(`${t(id)}/analytics/overview?window=${window}`),
  clients: (id: string, window: string) => get<ClientSummary[]>(`${t(id)}/analytics/clients?window=${window}&limit=100`),
  client: (id: string, client: string) =>
    get<ClientDetail>(`${t(id)}/analytics/clients/${encodeURIComponent(client)}?limit=200`),
  chains: (id: string, window: string) => get<Chain[]>(`${t(id)}/analytics/chains?window=${window}&limit=20`),
  cohorts: (id: string, window: string) => get<Cohort[]>(`${t(id)}/analytics/cohorts?window=${window}&limit=10`),
  canaryHits: (id: string, window: string) => get<CanaryHit[]>(`${t(id)}/analytics/canaries?window=${window}&limit=20`),

  users: () => get<User[]>("/v1/users"),
  updateUser: (id: string, body: { name?: string; disabled?: boolean; superadmin?: boolean; password?: string }) =>
    request<User>(`/v1/users/${encodeURIComponent(id)}`, { method: "PATCH", body }),
};

// atLeast mirrors the server's role order, so the UI can hide what a
// person cannot do. The server still checks every request.
const rank: Record<Role, number> = { viewer: 1, analyst: 2, admin: 3, owner: 4 };
export function atLeast(role: Role | undefined, min: Role): boolean {
  return role !== undefined && rank[role] >= rank[min];
}
