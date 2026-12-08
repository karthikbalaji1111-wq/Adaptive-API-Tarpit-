import { NavLink, Outlet, useNavigate, useOutletContext, useParams } from "react-router";

import { api, atLeast, type Role } from "../lib/api";
import { useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";

export interface ShellContext {
  role: Role | undefined;
  reloadTenants: () => void;
}

// useShell gives pages the signed in person's role in the current tenant.
export function useShell(): ShellContext {
  return useOutletContext<ShellContext>();
}

// Layout is the frame around every signed in page: a sidebar with the
// tenant switcher and the pages the person's role allows.
export function Layout() {
  const { me, signOut } = useSession();
  const { tenant } = useParams();
  const navigate = useNavigate();
  const tenants = useLoad("tenants", api.tenants);

  const role: Role | undefined = me?.user.superadmin ? "owner" : tenant ? me?.roles[tenant] : undefined;
  const links: { to: string; label: string; min: Role }[] = [
    { to: "", label: "Overview", min: "viewer" },
    { to: "clients", label: "Clients", min: "viewer" },
    { to: "policy", label: "Policy", min: "viewer" },
    { to: "canaries", label: "Canary lookup", min: "analyst" },
    { to: "audit", label: "Audit log", min: "analyst" },
    { to: "alerts", label: "Alerts", min: "admin" },
    { to: "keys", label: "API keys", min: "admin" },
    { to: "members", label: "Members", min: "admin" },
    { to: "settings", label: "Settings", min: "admin" },
  ];

  return (
    <div className="shell">
      <div className="sidebar-col">
      <aside className="sidebar">
        <div className="brand">Adaptive API Tarpit</div>
        <label className="field" style={{ padding: "0 8px" }}>
          Tenant
          <select
            value={tenant ?? ""}
            onChange={(e) => navigate(e.target.value ? `/t/${e.target.value}` : "/")}
            aria-label="Tenant"
          >
            <option value="">Choose a tenant</option>
            {tenants.data?.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name} ({t.id})
              </option>
            ))}
          </select>
        </label>
        {tenant && (
          <nav className="nav" aria-label="Tenant">
            {links
              .filter((l) => atLeast(role, l.min))
              .map((l) => (
                <NavLink key={l.to} to={`/t/${tenant}${l.to ? `/${l.to}` : ""}`} end={l.to === ""}>
                  {l.label}
                </NavLink>
              ))}
          </nav>
        )}
        {me?.user.superadmin && (
          <nav className="nav" aria-label="Administration">
            <div className="nav-label">Administration</div>
            <NavLink to="/admin/tenants">Tenants</NavLink>
            <NavLink to="/admin/users">Users</NavLink>
          </nav>
        )}
        <div className="sidebar-foot">
          <div className="muted" title={me?.user.email}>
            {me?.user.name || me?.user.email}
          </div>
          <NavLink to="/account">Account</NavLink>
          <button type="button" className="link" style={{ textAlign: "left" }} onClick={() => void signOut()}>
            Sign out
          </button>
        </div>
      </aside>
      </div>
      <main className="main">
        <Outlet context={{ role, reloadTenants: tenants.reload } satisfies ShellContext} />
      </main>
    </div>
  );
}
