import { useState, type FormEvent } from "react";
import { useParams } from "react-router";

import { useShell } from "../components/Layout";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api, atLeast, type Role } from "../lib/api";
import { ago, dateTime } from "../lib/format";
import { useAction, useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";

const ROLE_HELP: Record<Role, string> = {
  owner: "everything, including members",
  admin: "settings, policy and keys",
  analyst: "read everything and look up canaries",
  viewer: "read dashboards and the policy",
};

// Keys lists a tenant's API keys and creates new ones. The secret is shown
// once, right after it is made.
export function Keys() {
  const { tenant = "" } = useParams();
  const { role } = useShell();
  const keys = useLoad(`keys:${tenant}`, () => api.keys(tenant));
  const [name, setName] = useState("");
  const [keyRole, setKeyRole] = useState<Role>("viewer");
  const [expires, setExpires] = useState("2160h");
  const [secret, setSecret] = useState<string>();

  const create = useAction(async () => {
    const r = await api.createKey(tenant, { name, role: keyRole, expires_in: expires || undefined });
    setSecret(r.secret);
    setName("");
    keys.reload();
  });
  const revoke = useAction(async (id: string) => {
    await api.revokeKey(tenant, id);
    keys.reload();
  });

  const roles = (["admin", "analyst", "viewer"] as Role[]).filter((r) => atLeast(role, r));
  return (
    <div className="stack">
      <PageHead title="API keys" sub="For scripts and CI. A key belongs to this tenant only." />
      <ErrorBanner error={keys.error ?? create.error ?? revoke.error} />
      {secret && (
        <div className="banner">
          <strong>Copy this key now. It will not be shown again.</strong>
          <div className="secret" style={{ marginTop: 6 }}>
            {secret}
          </div>
          <div className="row" style={{ marginTop: 6 }}>
            <button type="button" onClick={() => void navigator.clipboard.writeText(secret)}>
              Copy
            </button>
            <button type="button" onClick={() => setSecret(undefined)}>
              Done
            </button>
          </div>
        </div>
      )}
      <form
        className="card row"
        onSubmit={(e: FormEvent) => {
          e.preventDefault();
          void create.run();
        }}
      >
        <label className="field">
          Name
          <input required maxLength={100} value={name} onChange={(e) => setName(e.target.value)} placeholder="deploy pipeline" />
        </label>
        <label className="field">
          Role
          <select value={keyRole} onChange={(e) => setKeyRole(e.target.value as Role)}>
            {roles.map((r) => (
              <option key={r} value={r}>
                {r}: {ROLE_HELP[r]}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          Expires after
          <select value={expires} onChange={(e) => setExpires(e.target.value)}>
            <option value="720h">30 days</option>
            <option value="2160h">90 days</option>
            <option value="8760h">1 year</option>
            <option value="">never</option>
          </select>
        </label>
        <button className="primary" type="submit" disabled={create.busy} style={{ alignSelf: "flex-end" }}>
          Create key
        </button>
      </form>
      <div className="card">
        {!keys.data && keys.loading ? (
          <Loading />
        ) : keys.data?.length === 0 ? (
          <Empty>No keys yet.</Empty>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Key</th>
                <th>Role</th>
                <th>Created</th>
                <th>Last used</th>
                <th>Expires</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {keys.data?.map((k) => (
                <tr key={k.id} style={{ opacity: k.revoked_at ? 0.55 : 1 }}>
                  <td>{k.name}</td>
                  <td className="mono">{k.prefix}…</td>
                  <td>{k.role}</td>
                  <td title={dateTime(k.created_at)}>
                    {ago(k.created_at)} <span className="muted">by {k.created_by}</span>
                  </td>
                  <td>{ago(k.last_used_at)}</td>
                  <td>{k.expires_at ? dateTime(k.expires_at) : "never"}</td>
                  <td className="num">
                    {k.revoked_at ? (
                      <span className="muted">revoked</span>
                    ) : (
                      <button
                        type="button"
                        className="danger"
                        disabled={revoke.busy}
                        onClick={() => window.confirm(`Revoke ${k.name}? Anything using it stops working at once.`) && void revoke.run(k.id)}
                      >
                        Revoke
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

// Members manages who can see and change this tenant.
export function Members() {
  const { tenant = "" } = useParams();
  const { role } = useShell();
  const isOwner = atLeast(role, "owner");
  const { me } = useSession();
  // Only superadmins may set someone else's first password.
  const canSetPassword = !!me?.user.superadmin;
  const members = useLoad(`members:${tenant}`, () => api.members(tenant));
  const [email, setEmail] = useState("");
  const [newRole, setNewRole] = useState<Role>("viewer");
  const [password, setPassword] = useState("");

  const add = useAction(async () => {
    await api.setMember(tenant, { email, role: newRole, password: password || undefined });
    setEmail("");
    setPassword("");
    members.reload();
  });
  const change = useAction(async (userEmail: string, r: Role) => {
    await api.setMember(tenant, { email: userEmail, role: r });
    members.reload();
  });
  const remove = useAction(async (userId: string) => {
    await api.removeMember(tenant, userId);
    members.reload();
  });

  return (
    <div className="stack">
      <PageHead title="Members" sub="People who can sign in to this tenant" />
      <ErrorBanner error={members.error ?? add.error ?? change.error ?? remove.error} />
      {isOwner && (
        <form
          className="card row"
          onSubmit={(e: FormEvent) => {
            e.preventDefault();
            void add.run();
          }}
        >
          <label className="field">
            Email
            <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} placeholder="person@company.com" />
          </label>
          <label className="field">
            Role
            <select value={newRole} onChange={(e) => setNewRole(e.target.value as Role)}>
              {(Object.keys(ROLE_HELP) as Role[]).map((r) => (
                <option key={r} value={r}>
                  {r}: {ROLE_HELP[r]}
                </option>
              ))}
            </select>
          </label>
          {canSetPassword && (
            <label className="field">
              First password (optional, for new people without SSO)
              <input type="password" minLength={12} value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" />
            </label>
          )}
          <button className="primary" type="submit" disabled={add.busy} style={{ alignSelf: "flex-end" }}>
            Add or update
          </button>
        </form>
      )}
      <div className="card">
        {!members.data && members.loading ? (
          <Loading />
        ) : (
          <table>
            <thead>
              <tr>
                <th>Person</th>
                <th>Role</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {members.data?.map((m) => (
                <tr key={m.user_id}>
                  <td>
                    {m.name || m.email}
                    {m.name && <div className="muted">{m.email}</div>}
                  </td>
                  <td>
                    {isOwner ? (
                      <select value={m.role} disabled={change.busy} onChange={(e) => void change.run(m.email, e.target.value as Role)} aria-label={`Role for ${m.email}`}>
                        {(Object.keys(ROLE_HELP) as Role[]).map((r) => (
                          <option key={r} value={r}>
                            {r}
                          </option>
                        ))}
                      </select>
                    ) : (
                      m.role
                    )}
                  </td>
                  <td className="num">
                    {isOwner && (
                      <button
                        type="button"
                        className="danger"
                        disabled={remove.busy}
                        onClick={() => window.confirm(`Remove ${m.email} from this tenant?`) && void remove.run(m.user_id)}
                      >
                        Remove
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}
