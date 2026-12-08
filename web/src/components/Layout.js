import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { NavLink, Outlet, useNavigate, useOutletContext, useParams } from "react-router";
import { api, atLeast } from "../lib/api";
import { useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";
// useShell gives pages the signed in person's role in the current tenant.
export function useShell() {
    return useOutletContext();
}
// Layout is the frame around every signed in page: a sidebar with the
// tenant switcher and the pages the person's role allows.
export function Layout() {
    const { me, signOut } = useSession();
    const { tenant } = useParams();
    const navigate = useNavigate();
    const tenants = useLoad("tenants", api.tenants);
    const role = me?.user.superadmin ? "owner" : tenant ? me?.roles[tenant] : undefined;
    const links = [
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
    return (_jsxs("div", { className: "shell", children: [_jsx("div", { className: "sidebar-col", children: _jsxs("aside", { className: "sidebar", children: [_jsx("div", { className: "brand", children: "Adaptive API Tarpit" }), _jsxs("label", { className: "field", style: { padding: "0 8px" }, children: ["Tenant", _jsxs("select", { value: tenant ?? "", onChange: (e) => navigate(e.target.value ? `/t/${e.target.value}` : "/"), "aria-label": "Tenant", children: [_jsx("option", { value: "", children: "Choose a tenant" }), tenants.data?.map((t) => (_jsxs("option", { value: t.id, children: [t.name, " (", t.id, ")"] }, t.id)))] })] }), tenant && (_jsx("nav", { className: "nav", "aria-label": "Tenant", children: links
                                .filter((l) => atLeast(role, l.min))
                                .map((l) => (_jsx(NavLink, { to: `/t/${tenant}${l.to ? `/${l.to}` : ""}`, end: l.to === "", children: l.label }, l.to))) })), me?.user.superadmin && (_jsxs("nav", { className: "nav", "aria-label": "Administration", children: [_jsx("div", { className: "nav-label", children: "Administration" }), _jsx(NavLink, { to: "/admin/tenants", children: "Tenants" }), _jsx(NavLink, { to: "/admin/users", children: "Users" })] })), _jsxs("div", { className: "sidebar-foot", children: [_jsx("div", { className: "muted", title: me?.user.email, children: me?.user.name || me?.user.email }), _jsx(NavLink, { to: "/account", children: "Account" }), _jsx("button", { type: "button", className: "link", style: { textAlign: "left" }, onClick: () => void signOut(), children: "Sign out" })] })] }) }), _jsx("main", { className: "main", children: _jsx(Outlet, { context: { role, reloadTenants: tenants.reload } }) })] }));
}
