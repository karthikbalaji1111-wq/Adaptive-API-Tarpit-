import { useEffect, useState, type FormEvent } from "react";
import { Link, Navigate, useNavigate, useParams } from "react-router";

import { useShell } from "../components/Layout";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api } from "../lib/api";
import { ago } from "../lib/format";
import { useAction, useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";

function splitHosts(s: string): string[] {
  return s
    .split(/[\s,]+/)
    .map((h) => h.trim())
    .filter(Boolean);
}

// Home sends people with one tenant straight to it, and shows a list
// otherwise.
export function Home() {
  const tenants = useLoad("tenants-home", api.tenants);
  if (tenants.data?.length === 1) return <Navigate to={`/t/${tenants.data[0]!.id}`} replace />;
  return (
    <div className="stack">
      <PageHead title="Tenants" sub="Each tenant is one protected API" />
      <ErrorBanner error={tenants.error} />
      <div className="card">
        {!tenants.data && tenants.loading ? (
          <Loading />
        ) : tenants.data?.length === 0 ? (
          <Empty>You do not have access to any tenant yet.</Empty>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Tenant</th>
                <th>Hosts</th>
                <th>Your role</th>
              </tr>
            </thead>
            <tbody>
              {tenants.data?.map((t) => (
                <tr key={t.id}>
                  <td>
                    <Link to={`/t/${t.id}`}>{t.name}</Link> <span className="muted mono">{t.id}</span>
                  </td>
                  <td className="mono">{t.hosts.join(", ")}</td>
                  <td>{t.role}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

// Settings changes a tenant's name, hosts and upstream.
export function Settings() {
  const { tenant = "" } = useParams();
  const { reloadTenants } = useShell();
  const { me } = useSession();
  // Only superadmins may change where traffic goes.
  const canRoute = !!me?.user.superadmin;
  const t = useLoad(`tenant:${tenant}`, () => api.tenant(tenant));
  const [name, setName] = useState("");
  const [hosts, setHosts] = useState("");
  const [upstream, setUpstream] = useState("");
  const [saved, setSaved] = useState(false);

  useEffect(() => {
    if (!t.data) return;
    setName(t.data.name);
    setHosts(t.data.hosts.join("\n"));
    setUpstream(t.data.upstream);
  }, [t.data]);

  const save = useAction(async (disabled?: boolean) => {
    setSaved(false);
    await api.updateTenant(tenant, disabled === undefined ? { name, hosts: splitHosts(hosts), upstream } : { disabled });
    setSaved(true);
    t.reload();
    reloadTenants();
  });

  return (
    <div className="stack">
      <PageHead title="Settings" sub="Where this tenant answers and where it forwards to" />
      <ErrorBanner error={t.error ?? save.error} />
      {saved && <div className="banner">Saved. Proxies pick up the change within seconds.</div>}
      {t.data && (
        <form
          className="card stack"
          style={{ maxWidth: 560 }}
          onSubmit={(e: FormEvent) => {
            e.preventDefault();
            void save.run();
          }}
        >
          <label className="field">
            Name
            <input required value={name} onChange={(e) => setName(e.target.value)} />
          </label>
          <label className="field">
            Hosts, one per line. Use * to catch every host no other tenant claims.
            <textarea rows={4} className="mono" value={hosts} readOnly={!canRoute} onChange={(e) => setHosts(e.target.value)} />
          </label>
          <label className="field">
            Upstream URL
            <input required type="url" value={upstream} readOnly={!canRoute} onChange={(e) => setUpstream(e.target.value)} />
          </label>
          {!canRoute && <div className="muted">Only a superadmin can change hosts and the upstream.</div>}
          <div className="row">
            <button className="primary" type="submit" disabled={save.busy}>
              Save
            </button>
          </div>
        </form>
      )}
      {t.data && (
        <div className="card stack" style={{ maxWidth: 560 }}>
          <h2 style={{ margin: 0 }}>{t.data.disabled ? "This tenant is disabled" : "Disable this tenant"}</h2>
          <div className="muted">
            {t.data.disabled
              ? "Proxies do not serve its hosts. Enable it to start protecting the API again."
              : "Proxies stop serving its hosts at once. Its policy, keys and history are kept."}
          </div>
          <div className="row">
            <button
              type="button"
              className={t.data.disabled ? "" : "danger"}
              disabled={save.busy}
              onClick={() => {
                const disable = !t.data!.disabled;
                if (!disable || window.confirm(`Disable ${t.data!.name}? Its traffic will no longer be served.`)) void save.run(disable);
              }}
            >
              {t.data.disabled ? "Enable tenant" : "Disable tenant"}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

// AdminTenants is for superadmins: every tenant, and a form to add one.
export function AdminTenants() {
  const { me } = useSession();
  const { reloadTenants } = useShell();
  const navigate = useNavigate();
  const tenants = useLoad("admin-tenants", api.tenants);
  const [id, setId] = useState("");
  const [name, setName] = useState("");
  const [hosts, setHosts] = useState("");
  const [upstream, setUpstream] = useState("");
  const [owner, setOwner] = useState("");

  const create = useAction(async () => {
    await api.createTenant({ id, name, hosts: splitHosts(hosts), upstream, owner_email: owner || undefined });
    reloadTenants();
    navigate(`/t/${id}/policy`);
  });

  if (me && !me.user.superadmin) return <Navigate to="/" replace />;
  return (
    <div className="stack">
      <PageHead title="All tenants" />
      <ErrorBanner error={tenants.error ?? create.error} />
      <form
        className="card stack"
        style={{ maxWidth: 640 }}
        onSubmit={(e: FormEvent) => {
          e.preventDefault();
          void create.run();
        }}
      >
        <h2 style={{ margin: 0 }}>Add a tenant</h2>
        <div className="grid-2">
          <label className="field">
            Id, used in URLs and keys
            <input required pattern="[a-z0-9][a-z0-9-]{1,38}[a-z0-9]" value={id} onChange={(e) => setId(e.target.value.toLowerCase())} placeholder="shop-eu" />
          </label>
          <label className="field">
            Name
            <input required value={name} onChange={(e) => setName(e.target.value)} placeholder="Shop, Europe" />
          </label>
        </div>
        <label className="field">
          Hosts, separated by spaces or commas
          <input required value={hosts} onChange={(e) => setHosts(e.target.value)} placeholder="api.shop.example" />
        </label>
        <label className="field">
          Upstream URL
          <input required type="url" value={upstream} onChange={(e) => setUpstream(e.target.value)} placeholder="http://shop-api.internal:8000" />
        </label>
        <label className="field">
          Owner email (optional)
          <input type="email" value={owner} onChange={(e) => setOwner(e.target.value)} />
        </label>
        <div className="muted">The tenant starts with an empty policy, so it forwards everything until you add rules.</div>
        <div className="row">
          <button className="primary" type="submit" disabled={create.busy}>
            Create tenant
          </button>
        </div>
      </form>
      <div className="card">
        {!tenants.data && tenants.loading ? (
          <Loading />
        ) : (
          <table>
            <thead>
              <tr>
                <th>Tenant</th>
                <th>Hosts</th>
                <th>Upstream</th>
                <th className="num">Policy</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              {tenants.data?.map((t) => (
                <tr key={t.id}>
                  <td>
                    <Link to={`/t/${t.id}`}>{t.name}</Link> <span className="muted mono">{t.id}</span>
                  </td>
                  <td className="mono">{t.hosts.join(", ")}</td>
                  <td className="mono">{t.upstream}</td>
                  <td className="num">v{t.policy_version}</td>
                  <td>{t.disabled ? "disabled" : "serving"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

// AdminUsers is for superadmins: everyone who can sign in.
export function AdminUsers() {
  const { me } = useSession();
  const users = useLoad("admin-users", api.users);
  const update = useAction(async (id: string, body: Parameters<typeof api.updateUser>[1]) => {
    await api.updateUser(id, body);
    users.reload();
  });

  if (me && !me.user.superadmin) return <Navigate to="/" replace />;
  return (
    <div className="stack">
      <PageHead title="Users" />
      <ErrorBanner error={users.error ?? update.error} />
      <div className="card">
        {!users.data && users.loading ? (
          <Loading />
        ) : (
          <table>
            <thead>
              <tr>
                <th>Person</th>
                <th>Sign in</th>
                <th>Last sign in</th>
                <th>Status</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {users.data?.map((u) => {
                const self = u.id === me?.user.id;
                return (
                  <tr key={u.id} style={{ opacity: u.disabled ? 0.55 : 1 }}>
                    <td>
                      {u.name || u.email}
                      {u.name && <div className="muted">{u.email}</div>}
                    </td>
                    <td>{[u.has_password && "password", u.sso && "SSO"].filter(Boolean).join(", ") || "invited"}</td>
                    <td>{ago(u.last_login_at)}</td>
                    <td>
                      {u.superadmin ? "superadmin" : "member"}
                      {u.disabled && ", disabled"}
                    </td>
                    <td className="num">
                      <div className="row" style={{ justifyContent: "flex-end" }}>
                        <button
                          type="button"
                          disabled={update.busy}
                          onClick={() => {
                            const pw = window.prompt(`New password for ${u.email} (at least 12 characters)`);
                            if (pw) void update.run(u.id, { password: pw });
                          }}
                        >
                          Set password
                        </button>
                        {!self && (
                          <button type="button" disabled={update.busy} onClick={() => void update.run(u.id, { superadmin: !u.superadmin })}>
                            {u.superadmin ? "Remove superadmin" : "Make superadmin"}
                          </button>
                        )}
                        {!self && (
                          <button
                            type="button"
                            className={u.disabled ? "" : "danger"}
                            disabled={update.busy}
                            onClick={() => void update.run(u.id, { disabled: !u.disabled })}
                          >
                            {u.disabled ? "Enable" : "Disable"}
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

// Account lets people change their own password.
export function Account() {
  const { me, refresh } = useSession();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const change = useAction(async () => {
    await api.changePassword(current, next);
    // Changing a password signs out every session, this one included.
    await refresh();
  });

  // Accounts without a password sign in through single sign-on, and only
  // a superadmin can give them one.
  if (me && !me.user.has_password) {
    return (
      <div className="stack">
        <PageHead title="Account" sub={me.user.email} />
        <div className="card muted" style={{ maxWidth: 420 }}>
          You sign in with single sign-on, so this account has no password to change. If you need one, ask a
          superadmin to set it.
        </div>
      </div>
    );
  }

  return (
    <div className="stack">
      <PageHead title="Account" sub={me?.user.email} />
      <ErrorBanner error={change.error} />
      <form
        className="card stack"
        style={{ maxWidth: 420 }}
        onSubmit={(e: FormEvent) => {
          e.preventDefault();
          void change.run();
        }}
      >
        <h2 style={{ margin: 0 }}>Change password</h2>
        <label className="field">
          Current password
          <input type="password" required autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} />
        </label>
        <label className="field">
          New password, at least 12 characters
          <input type="password" required minLength={12} autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} />
        </label>
        <div className="muted">You will be signed out everywhere and asked to sign in again.</div>
        <div className="row">
          <button className="primary" type="submit" disabled={change.busy}>
            Save password
          </button>
        </div>
      </form>
    </div>
  );
}
