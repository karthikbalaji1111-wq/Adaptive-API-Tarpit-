import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { useEffect, useState } from "react";
import { Link, Navigate, useNavigate, useParams } from "react-router";
import { useShell } from "../components/Layout";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api } from "../lib/api";
import { ago } from "../lib/format";
import { useAction, useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";
function splitHosts(s) {
    return s
        .split(/[\s,]+/)
        .map((h) => h.trim())
        .filter(Boolean);
}
// Home sends people with one tenant straight to it, and shows a list
// otherwise.
export function Home() {
    const tenants = useLoad("tenants-home", api.tenants);
    if (tenants.data?.length === 1)
        return _jsx(Navigate, { to: `/t/${tenants.data[0].id}`, replace: true });
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Tenants", sub: "Each tenant is one protected API" }), _jsx(ErrorBanner, { error: tenants.error }), _jsx("div", { className: "card", children: !tenants.data && tenants.loading ? (_jsx(Loading, {})) : tenants.data?.length === 0 ? (_jsx(Empty, { children: "You do not have access to any tenant yet." })) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Tenant" }), _jsx("th", { children: "Hosts" }), _jsx("th", { children: "Your role" })] }) }), _jsx("tbody", { children: tenants.data?.map((t) => (_jsxs("tr", { children: [_jsxs("td", { children: [_jsx(Link, { to: `/t/${t.id}`, children: t.name }), " ", _jsx("span", { className: "muted mono", children: t.id })] }), _jsx("td", { className: "mono", children: t.hosts.join(", ") }), _jsx("td", { children: t.role })] }, t.id))) })] })) })] }));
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
        if (!t.data)
            return;
        setName(t.data.name);
        setHosts(t.data.hosts.join("\n"));
        setUpstream(t.data.upstream);
    }, [t.data]);
    const save = useAction(async (disabled) => {
        setSaved(false);
        await api.updateTenant(tenant, disabled === undefined ? { name, hosts: splitHosts(hosts), upstream } : { disabled });
        setSaved(true);
        t.reload();
        reloadTenants();
    });
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Settings", sub: "Where this tenant answers and where it forwards to" }), _jsx(ErrorBanner, { error: t.error ?? save.error }), saved && _jsx("div", { className: "banner", children: "Saved. Proxies pick up the change within seconds." }), t.data && (_jsxs("form", { className: "card stack", style: { maxWidth: 560 }, onSubmit: (e) => {
                    e.preventDefault();
                    void save.run();
                }, children: [_jsxs("label", { className: "field", children: ["Name", _jsx("input", { required: true, value: name, onChange: (e) => setName(e.target.value) })] }), _jsxs("label", { className: "field", children: ["Hosts, one per line. Use * to catch every host no other tenant claims.", _jsx("textarea", { rows: 4, className: "mono", value: hosts, readOnly: !canRoute, onChange: (e) => setHosts(e.target.value) })] }), _jsxs("label", { className: "field", children: ["Upstream URL", _jsx("input", { required: true, type: "url", value: upstream, readOnly: !canRoute, onChange: (e) => setUpstream(e.target.value) })] }), !canRoute && _jsx("div", { className: "muted", children: "Only a superadmin can change hosts and the upstream." }), _jsx("div", { className: "row", children: _jsx("button", { className: "primary", type: "submit", disabled: save.busy, children: "Save" }) })] })), t.data && (_jsxs("div", { className: "card stack", style: { maxWidth: 560 }, children: [_jsx("h2", { style: { margin: 0 }, children: t.data.disabled ? "This tenant is disabled" : "Disable this tenant" }), _jsx("div", { className: "muted", children: t.data.disabled
                            ? "Proxies do not serve its hosts. Enable it to start protecting the API again."
                            : "Proxies stop serving its hosts at once. Its policy, keys and history are kept." }), _jsx("div", { className: "row", children: _jsx("button", { type: "button", className: t.data.disabled ? "" : "danger", disabled: save.busy, onClick: () => {
                                const disable = !t.data.disabled;
                                if (!disable || window.confirm(`Disable ${t.data.name}? Its traffic will no longer be served.`))
                                    void save.run(disable);
                            }, children: t.data.disabled ? "Enable tenant" : "Disable tenant" }) })] }))] }));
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
    if (me && !me.user.superadmin)
        return _jsx(Navigate, { to: "/", replace: true });
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "All tenants" }), _jsx(ErrorBanner, { error: tenants.error ?? create.error }), _jsxs("form", { className: "card stack", style: { maxWidth: 640 }, onSubmit: (e) => {
                    e.preventDefault();
                    void create.run();
                }, children: [_jsx("h2", { style: { margin: 0 }, children: "Add a tenant" }), _jsxs("div", { className: "grid-2", children: [_jsxs("label", { className: "field", children: ["Id, used in URLs and keys", _jsx("input", { required: true, pattern: "[a-z0-9][a-z0-9-]{1,38}[a-z0-9]", value: id, onChange: (e) => setId(e.target.value.toLowerCase()), placeholder: "shop-eu" })] }), _jsxs("label", { className: "field", children: ["Name", _jsx("input", { required: true, value: name, onChange: (e) => setName(e.target.value), placeholder: "Shop, Europe" })] })] }), _jsxs("label", { className: "field", children: ["Hosts, separated by spaces or commas", _jsx("input", { required: true, value: hosts, onChange: (e) => setHosts(e.target.value), placeholder: "api.shop.example" })] }), _jsxs("label", { className: "field", children: ["Upstream URL", _jsx("input", { required: true, type: "url", value: upstream, onChange: (e) => setUpstream(e.target.value), placeholder: "http://shop-api.internal:8000" })] }), _jsxs("label", { className: "field", children: ["Owner email (optional)", _jsx("input", { type: "email", value: owner, onChange: (e) => setOwner(e.target.value) })] }), _jsx("div", { className: "muted", children: "The tenant starts with an empty policy, so it forwards everything until you add rules." }), _jsx("div", { className: "row", children: _jsx("button", { className: "primary", type: "submit", disabled: create.busy, children: "Create tenant" }) })] }), _jsx("div", { className: "card", children: !tenants.data && tenants.loading ? (_jsx(Loading, {})) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Tenant" }), _jsx("th", { children: "Hosts" }), _jsx("th", { children: "Upstream" }), _jsx("th", { className: "num", children: "Policy" }), _jsx("th", { children: "Status" })] }) }), _jsx("tbody", { children: tenants.data?.map((t) => (_jsxs("tr", { children: [_jsxs("td", { children: [_jsx(Link, { to: `/t/${t.id}`, children: t.name }), " ", _jsx("span", { className: "muted mono", children: t.id })] }), _jsx("td", { className: "mono", children: t.hosts.join(", ") }), _jsx("td", { className: "mono", children: t.upstream }), _jsxs("td", { className: "num", children: ["v", t.policy_version] }), _jsx("td", { children: t.disabled ? "disabled" : "serving" })] }, t.id))) })] })) })] }));
}
// AdminUsers is for superadmins: everyone who can sign in.
export function AdminUsers() {
    const { me } = useSession();
    const users = useLoad("admin-users", api.users);
    const update = useAction(async (id, body) => {
        await api.updateUser(id, body);
        users.reload();
    });
    if (me && !me.user.superadmin)
        return _jsx(Navigate, { to: "/", replace: true });
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Users" }), _jsx(ErrorBanner, { error: users.error ?? update.error }), _jsx("div", { className: "card", children: !users.data && users.loading ? (_jsx(Loading, {})) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Person" }), _jsx("th", { children: "Sign in" }), _jsx("th", { children: "Last sign in" }), _jsx("th", { children: "Status" }), _jsx("th", {})] }) }), _jsx("tbody", { children: users.data?.map((u) => {
                                const self = u.id === me?.user.id;
                                return (_jsxs("tr", { style: { opacity: u.disabled ? 0.55 : 1 }, children: [_jsxs("td", { children: [u.name || u.email, u.name && _jsx("div", { className: "muted", children: u.email })] }), _jsx("td", { children: [u.has_password && "password", u.sso && "SSO"].filter(Boolean).join(", ") || "invited" }), _jsx("td", { children: ago(u.last_login_at) }), _jsxs("td", { children: [u.superadmin ? "superadmin" : "member", u.disabled && ", disabled"] }), _jsx("td", { className: "num", children: _jsxs("div", { className: "row", style: { justifyContent: "flex-end" }, children: [_jsx("button", { type: "button", disabled: update.busy, onClick: () => {
                                                            const pw = window.prompt(`New password for ${u.email} (at least 12 characters)`);
                                                            if (pw)
                                                                void update.run(u.id, { password: pw });
                                                        }, children: "Set password" }), !self && (_jsx("button", { type: "button", disabled: update.busy, onClick: () => void update.run(u.id, { superadmin: !u.superadmin }), children: u.superadmin ? "Remove superadmin" : "Make superadmin" })), !self && (_jsx("button", { type: "button", className: u.disabled ? "" : "danger", disabled: update.busy, onClick: () => void update.run(u.id, { disabled: !u.disabled }), children: u.disabled ? "Enable" : "Disable" }))] }) })] }, u.id));
                            }) })] })) })] }));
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
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Account", sub: me?.user.email }), _jsx(ErrorBanner, { error: change.error }), _jsxs("form", { className: "card stack", style: { maxWidth: 420 }, onSubmit: (e) => {
                    e.preventDefault();
                    void change.run();
                }, children: [_jsx("h2", { style: { margin: 0 }, children: me?.user.has_password ? "Change password" : "Set a password" }), me?.user.has_password && (_jsxs("label", { className: "field", children: ["Current password", _jsx("input", { type: "password", required: true, autoComplete: "current-password", value: current, onChange: (e) => setCurrent(e.target.value) })] })), _jsxs("label", { className: "field", children: ["New password, at least 12 characters", _jsx("input", { type: "password", required: true, minLength: 12, autoComplete: "new-password", value: next, onChange: (e) => setNext(e.target.value) })] }), _jsx("div", { className: "muted", children: "You will be signed out everywhere and asked to sign in again." }), _jsx("div", { className: "row", children: _jsx("button", { className: "primary", type: "submit", disabled: change.busy, children: "Save password" }) })] })] }));
}
