import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { useState } from "react";
import { useParams } from "react-router";
import { useShell } from "../components/Layout";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api, atLeast } from "../lib/api";
import { ago, dateTime } from "../lib/format";
import { useAction, useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";
const ROLE_HELP = {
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
    const [keyRole, setKeyRole] = useState("viewer");
    const [expires, setExpires] = useState("2160h");
    const [secret, setSecret] = useState();
    const create = useAction(async () => {
        const r = await api.createKey(tenant, { name, role: keyRole, expires_in: expires || undefined });
        setSecret(r.secret);
        setName("");
        keys.reload();
    });
    const revoke = useAction(async (id) => {
        await api.revokeKey(tenant, id);
        keys.reload();
    });
    const roles = ["admin", "analyst", "viewer"].filter((r) => atLeast(role, r));
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "API keys", sub: "For scripts and CI. A key belongs to this tenant only." }), _jsx(ErrorBanner, { error: keys.error ?? create.error ?? revoke.error }), secret && (_jsxs("div", { className: "banner", children: [_jsx("strong", { children: "Copy this key now. It will not be shown again." }), _jsx("div", { className: "secret", style: { marginTop: 6 }, children: secret }), _jsxs("div", { className: "row", style: { marginTop: 6 }, children: [_jsx("button", { type: "button", onClick: () => void navigator.clipboard.writeText(secret), children: "Copy" }), _jsx("button", { type: "button", onClick: () => setSecret(undefined), children: "Done" })] })] })), _jsxs("form", { className: "card row", onSubmit: (e) => {
                    e.preventDefault();
                    void create.run();
                }, children: [_jsxs("label", { className: "field", children: ["Name", _jsx("input", { required: true, maxLength: 100, value: name, onChange: (e) => setName(e.target.value), placeholder: "deploy pipeline" })] }), _jsxs("label", { className: "field", children: ["Role", _jsx("select", { value: keyRole, onChange: (e) => setKeyRole(e.target.value), children: roles.map((r) => (_jsxs("option", { value: r, children: [r, ": ", ROLE_HELP[r]] }, r))) })] }), _jsxs("label", { className: "field", children: ["Expires after", _jsxs("select", { value: expires, onChange: (e) => setExpires(e.target.value), children: [_jsx("option", { value: "720h", children: "30 days" }), _jsx("option", { value: "2160h", children: "90 days" }), _jsx("option", { value: "8760h", children: "1 year" }), _jsx("option", { value: "", children: "never" })] })] }), _jsx("button", { className: "primary", type: "submit", disabled: create.busy, style: { alignSelf: "flex-end" }, children: "Create key" })] }), _jsx("div", { className: "card", children: !keys.data && keys.loading ? (_jsx(Loading, {})) : keys.data?.length === 0 ? (_jsx(Empty, { children: "No keys yet." })) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Name" }), _jsx("th", { children: "Key" }), _jsx("th", { children: "Role" }), _jsx("th", { children: "Created" }), _jsx("th", { children: "Last used" }), _jsx("th", { children: "Expires" }), _jsx("th", {})] }) }), _jsx("tbody", { children: keys.data?.map((k) => (_jsxs("tr", { style: { opacity: k.revoked_at ? 0.55 : 1 }, children: [_jsx("td", { children: k.name }), _jsxs("td", { className: "mono", children: [k.prefix, "\u2026"] }), _jsx("td", { children: k.role }), _jsxs("td", { title: dateTime(k.created_at), children: [ago(k.created_at), " ", _jsxs("span", { className: "muted", children: ["by ", k.created_by] })] }), _jsx("td", { children: ago(k.last_used_at) }), _jsx("td", { children: k.expires_at ? dateTime(k.expires_at) : "never" }), _jsx("td", { className: "num", children: k.revoked_at ? (_jsx("span", { className: "muted", children: "revoked" })) : (_jsx("button", { type: "button", className: "danger", disabled: revoke.busy, onClick: () => window.confirm(`Revoke ${k.name}? Anything using it stops working at once.`) && void revoke.run(k.id), children: "Revoke" })) })] }, k.id))) })] })) })] }));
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
    const [newRole, setNewRole] = useState("viewer");
    const [password, setPassword] = useState("");
    const add = useAction(async () => {
        await api.setMember(tenant, { email, role: newRole, password: password || undefined });
        setEmail("");
        setPassword("");
        members.reload();
    });
    const change = useAction(async (userEmail, r) => {
        await api.setMember(tenant, { email: userEmail, role: r });
        members.reload();
    });
    const remove = useAction(async (userId) => {
        await api.removeMember(tenant, userId);
        members.reload();
    });
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Members", sub: "People who can sign in to this tenant" }), _jsx(ErrorBanner, { error: members.error ?? add.error ?? change.error ?? remove.error }), isOwner && (_jsxs("form", { className: "card row", onSubmit: (e) => {
                    e.preventDefault();
                    void add.run();
                }, children: [_jsxs("label", { className: "field", children: ["Email", _jsx("input", { type: "email", required: true, value: email, onChange: (e) => setEmail(e.target.value), placeholder: "person@company.com" })] }), _jsxs("label", { className: "field", children: ["Role", _jsx("select", { value: newRole, onChange: (e) => setNewRole(e.target.value), children: Object.keys(ROLE_HELP).map((r) => (_jsxs("option", { value: r, children: [r, ": ", ROLE_HELP[r]] }, r))) })] }), canSetPassword && (_jsxs("label", { className: "field", children: ["First password (optional, for new people without SSO)", _jsx("input", { type: "password", minLength: 12, value: password, onChange: (e) => setPassword(e.target.value), autoComplete: "new-password" })] })), _jsx("button", { className: "primary", type: "submit", disabled: add.busy, style: { alignSelf: "flex-end" }, children: "Add or update" })] })), _jsx("div", { className: "card", children: !members.data && members.loading ? (_jsx(Loading, {})) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Person" }), _jsx("th", { children: "Role" }), _jsx("th", {})] }) }), _jsx("tbody", { children: members.data?.map((m) => (_jsxs("tr", { children: [_jsxs("td", { children: [m.name || m.email, m.name && _jsx("div", { className: "muted", children: m.email })] }), _jsx("td", { children: isOwner ? (_jsx("select", { value: m.role, disabled: change.busy, onChange: (e) => void change.run(m.email, e.target.value), "aria-label": `Role for ${m.email}`, children: Object.keys(ROLE_HELP).map((r) => (_jsx("option", { value: r, children: r }, r))) })) : (m.role) }), _jsx("td", { className: "num", children: isOwner && (_jsx("button", { type: "button", className: "danger", disabled: remove.busy, onClick: () => window.confirm(`Remove ${m.email} from this tenant?`) && void remove.run(m.user_id), children: "Remove" })) })] }, m.user_id))) })] })) })] }));
}
