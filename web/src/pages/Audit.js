import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { useCallback, useEffect, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { useShell } from "../components/Layout";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api, atLeast } from "../lib/api";
import { ago, dateTime } from "../lib/format";
import { useLoad } from "../lib/hooks";
// AuditLog lists every change made to this tenant, newest first, with
// paging back in time. Admins can download the whole log.
export function AuditLog() {
    const { tenant = "" } = useParams();
    const { role } = useShell();
    const first = useLoad(`audit:${tenant}`, () => api.audit(tenant));
    const [older, setOlder] = useState([]);
    const [more, setMore] = useState(true);
    const [error, setError] = useState();
    const rows = [...(first.data ?? []), ...older];
    async function loadMore() {
        const last = rows[rows.length - 1];
        if (!last)
            return;
        try {
            const page = await api.audit(tenant, last.id);
            setOlder((o) => [...o, ...page]);
            setMore(page.length === 100);
        }
        catch (e) {
            setError(e instanceof Error ? e.message : String(e));
        }
    }
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Audit log", sub: "Every change to this tenant, and who made it", children: atLeast(role, "admin") && (_jsx("a", { className: "button", href: api.auditExportURL(tenant), download: true, children: "Download all" })) }), _jsx(ErrorBanner, { error: first.error ?? error }), _jsxs("div", { className: "card", children: [!first.data && first.loading ? (_jsx(Loading, {})) : rows.length === 0 ? (_jsx(Empty, { children: "Nothing recorded yet." })) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "When" }), _jsx("th", { children: "Who" }), _jsx("th", { children: "What" }), _jsx("th", { children: "Details" })] }) }), _jsx("tbody", { children: rows.map((e) => (_jsxs("tr", { children: [_jsx("td", { title: dateTime(e.at), style: { whiteSpace: "nowrap" }, children: ago(e.at) }), _jsx("td", { children: e.actor }), _jsxs("td", { children: [_jsx("span", { className: "mono", children: e.action }), e.target && _jsx("div", { className: "muted mono", children: e.target })] }), _jsx("td", { className: "mono muted", style: { wordBreak: "break-all" }, children: JSON.stringify(e.details) })] }, e.id))) })] })), first.data?.length === 100 && more && (_jsx("div", { className: "row", style: { justifyContent: "center", marginTop: 12 }, children: _jsx("button", { type: "button", onClick: () => void loadMore(), children: "Load older entries" }) }))] })] }));
}
// CanaryLookup answers: this fake value turned up somewhere, who took it?
// A link can carry the id as ?token=, and then it is looked up at once.
export function CanaryLookup() {
    const { tenant = "" } = useParams();
    const [params] = useSearchParams();
    const linked = params.get("token") ?? "";
    const [token, setToken] = useState(linked);
    const [found, setFound] = useState();
    const [error, setError] = useState();
    const [busy, setBusy] = useState(false);
    const lookup = useCallback(async (id) => {
        setBusy(true);
        setError(undefined);
        setFound(undefined);
        try {
            setFound(await api.canary(tenant, id.trim()));
        }
        catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        }
        finally {
            setBusy(false);
        }
    }, [tenant]);
    useEffect(() => {
        if (linked) {
            setToken(linked);
            void lookup(linked);
        }
    }, [linked, lookup]);
    function submit(e) {
        e.preventDefault();
        void lookup(token);
    }
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Canary lookup", sub: "Find out which client received a planted record" }), _jsxs("div", { className: "card stack", children: [_jsx("p", { className: "muted", style: { margin: 0 }, children: "Every faked list carries one planted record with an id tied to the client that received it. If that id shows up in a competitor's catalog, a price feed or a data dump, paste it here. Lookups are recorded in the audit log." }), _jsxs("form", { className: "row", onSubmit: submit, children: [_jsx("input", { required: true, value: token, onChange: (e) => setToken(e.target.value), placeholder: "for example 734218650", "aria-label": "Canary id" }), _jsx("button", { className: "primary", type: "submit", disabled: busy, children: "Look up" })] }), _jsx(ErrorBanner, { error: error }), found && (_jsx("table", { children: _jsxs("tbody", { children: [_jsxs("tr", { children: [_jsx("th", { children: "Client" }), _jsx("td", { children: _jsx(Link, { className: "mono", to: `/t/${tenant}/clients/${found.client_id}`, children: found.client_id }) })] }), _jsxs("tr", { children: [_jsx("th", { children: "IP address" }), _jsx("td", { className: "mono", children: found.ip })] }), _jsxs("tr", { children: [_jsx("th", { children: "Route" }), _jsx("td", { className: "mono", children: found.route })] }), _jsxs("tr", { children: [_jsx("th", { children: "First handed out" }), _jsx("td", { children: dateTime(found.first_seen) })] })] }) }))] })] }));
}
