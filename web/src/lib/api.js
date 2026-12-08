// A small typed client for the control plane API. The session cookie is
// sent by the browser; we add the CSRF token on anything that changes data.
// ApiError carries the status so callers can react to 401, 412 and so on.
export class ApiError extends Error {
    status;
    constructor(status, message) {
        super(message);
        this.status = status;
    }
}
let csrfToken = "";
let onUnauthorized = () => { };
export function setCsrfToken(token) {
    csrfToken = token;
}
export function setUnauthorizedHandler(fn) {
    onUnauthorized = fn;
}
async function request(path, opts = {}) {
    const method = opts.method ?? "GET";
    const headers = { Accept: "application/json", ...opts.headers };
    if (method !== "GET")
        headers["X-CSRF-Token"] = csrfToken;
    let body;
    if (opts.raw !== undefined) {
        body = opts.raw;
        headers["Content-Type"] = "application/json";
    }
    else if (opts.body !== undefined) {
        body = JSON.stringify(opts.body);
        headers["Content-Type"] = "application/json";
    }
    const res = await fetch(path, { method, headers, body, credentials: "same-origin" });
    if (res.status === 401 && !path.startsWith("/v1/auth/"))
        onUnauthorized();
    if (!res.ok) {
        let msg = res.statusText;
        try {
            const j = (await res.json());
            if (j.error)
                msg = j.error;
        }
        catch {
            // Not JSON; keep the status text.
        }
        throw new ApiError(res.status, msg);
    }
    const data = res.status === 204 ? undefined : (await res.json());
    return { data, etag: res.headers.get("ETag") };
}
async function get(path) {
    return (await request(path)).data;
}
const t = (tenant) => `/v1/tenants/${encodeURIComponent(tenant)}`;
export const api = {
    authConfig: () => get("/v1/auth/config"),
    me: () => get("/v1/auth/me"),
    login: async (email, password) => (await request("/v1/auth/login", { method: "POST", body: { email, password } })).data,
    logout: () => request("/v1/auth/logout", { method: "POST" }),
    changePassword: (current_password, new_password) => request("/v1/auth/password", { method: "POST", body: { current_password, new_password } }),
    tenants: () => get("/v1/tenants"),
    tenant: (id) => get(t(id)),
    createTenant: (body) => request("/v1/tenants", { method: "POST", body }),
    updateTenant: (id, body) => request(t(id), { method: "PATCH", body }),
    policy: (id) => request(`${t(id)}/policy`),
    publishPolicy: (id, raw, etag) => request(`${t(id)}/policy`, {
        method: "PUT",
        raw,
        headers: etag ? { "If-Match": etag } : {},
    }),
    validatePolicy: async (id, raw) => (await request(`${t(id)}/policy/validate`, { method: "POST", raw })).data,
    testPolicy: async (id, body) => (await request(`${t(id)}/policy/test`, { method: "POST", body })).data,
    policyHistory: (id) => get(`${t(id)}/policy/history?limit=100`),
    policyVersion: (id, v) => get(`${t(id)}/policy/versions/${v}`),
    rollback: (id, version) => request(`${t(id)}/policy/rollback`, { method: "POST", body: { version } }),
    members: (id) => get(`${t(id)}/members`),
    setMember: (id, body) => request(`${t(id)}/members`, { method: "PUT", body }),
    removeMember: (id, userId) => request(`${t(id)}/members/${encodeURIComponent(userId)}`, { method: "DELETE" }),
    keys: (id) => get(`${t(id)}/keys`),
    createKey: async (id, body) => (await request(`${t(id)}/keys`, { method: "POST", body })).data,
    revokeKey: (id, keyId) => request(`${t(id)}/keys/${encodeURIComponent(keyId)}`, { method: "DELETE" }),
    webhooks: (id) => get(`${t(id)}/webhooks`),
    createWebhook: async (id, body) => (await request(`${t(id)}/webhooks`, { method: "POST", body })).data,
    updateWebhook: (id, hook, body) => request(`${t(id)}/webhooks/${encodeURIComponent(hook)}`, { method: "PATCH", body }),
    deleteWebhook: (id, hook) => request(`${t(id)}/webhooks/${encodeURIComponent(hook)}`, { method: "DELETE" }),
    rotateWebhook: async (id, hook) => (await request(`${t(id)}/webhooks/${encodeURIComponent(hook)}/rotate`, {
        method: "POST",
    })).data,
    pingWebhook: async (id, hook) => (await request(`${t(id)}/webhooks/${encodeURIComponent(hook)}/test`, { method: "POST" })).data,
    deliveries: (id, hook) => get(`${t(id)}/webhooks/${encodeURIComponent(hook)}/deliveries?limit=20`),
    audit: (id, before) => get(`${t(id)}/audit?limit=100${before ? `&before=${before}` : ""}`),
    // A plain link, so the browser streams the file straight to disk.
    auditExportURL: (id) => `${t(id)}/audit/export`,
    canary: (id, token) => get(`${t(id)}/canaries/${encodeURIComponent(token)}`),
    overview: (id, window) => get(`${t(id)}/analytics/overview?window=${window}`),
    clients: (id, window) => get(`${t(id)}/analytics/clients?window=${window}&limit=100`),
    client: (id, client) => get(`${t(id)}/analytics/clients/${encodeURIComponent(client)}?limit=200`),
    chains: (id, window) => get(`${t(id)}/analytics/chains?window=${window}&limit=20`),
    cohorts: (id, window) => get(`${t(id)}/analytics/cohorts?window=${window}&limit=10`),
    canaryHits: (id, window) => get(`${t(id)}/analytics/canaries?window=${window}&limit=20`),
    users: () => get("/v1/users"),
    updateUser: (id, body) => request(`/v1/users/${encodeURIComponent(id)}`, { method: "PATCH", body }),
};
// atLeast mirrors the server's role order, so the UI can hide what a
// person cannot do. The server still checks every request.
const rank = { viewer: 1, analyst: 2, admin: 3, owner: 4 };
export function atLeast(role, min) {
    return role !== undefined && rank[role] >= rank[min];
}
