import { jsx as _jsx, jsxs as _jsxs, Fragment as _Fragment } from "react/jsx-runtime";
import { useState } from "react";
import { useParams } from "react-router";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api } from "../lib/api";
import { ago, dateTime, ms } from "../lib/format";
import { useAction, useLoad } from "../lib/hooks";
const EVENTS = [
    { id: "client.flagged", label: "Flagged clients", help: "a client's risk score reaches the threshold" },
    { id: "chain.detected", label: "Linked crawls", help: "the scorer links rotating addresses into one crawl" },
    { id: "canary.followed", label: "Canary hits", help: "a client asks for a record that exists only in fake data" },
];
// Alerts manages the webhooks that hear about new bots. Each secret is
// shown once, when it is made or rotated.
export function Alerts() {
    const { tenant = "" } = useParams();
    const hooks = useLoad(`webhooks:${tenant}`, () => api.webhooks(tenant));
    const [url, setUrl] = useState("");
    const [events, setEvents] = useState(EVENTS.map((e) => e.id));
    const [minScore, setMinScore] = useState(80);
    const [format, setFormat] = useState("json");
    const [secret, setSecret] = useState();
    const [open, setOpen] = useState();
    const create = useAction(async () => {
        const r = await api.createWebhook(tenant, { url, events, min_score: minScore, format });
        setSecret({ value: r.secret });
        setUrl("");
        hooks.reload();
    });
    const toggle = (id) => setEvents((cur) => (cur.includes(id) ? cur.filter((e) => e !== id) : [...cur, id]));
    return (_jsxs("div", { className: "stack", children: [_jsx(PageHead, { title: "Alerts", sub: "Webhooks hear about new bots within a minute. Each delivery is signed, so your receiver can check it came from here." }), _jsx(ErrorBanner, { error: hooks.error ?? create.error }), secret && _jsx(SecretBanner, { secret: secret, onDone: () => setSecret(undefined) }), _jsxs("form", { className: "card row", onSubmit: (e) => {
                    e.preventDefault();
                    void create.run();
                }, children: [_jsxs("label", { className: "field", style: { flex: 2 }, children: ["Receiver URL", _jsx("input", { type: "url", required: true, value: url, onChange: (e) => setUrl(e.target.value), placeholder: "https://hooks.example.com/tarpit" })] }), _jsxs("fieldset", { className: "field", children: [_jsx("legend", { children: "Send" }), EVENTS.map((e) => (_jsxs("label", { title: `Sent when ${e.help}`, className: "row", style: { gap: 6 }, children: [_jsx("input", { type: "checkbox", checked: events.includes(e.id), onChange: () => toggle(e.id) }), e.label] }, e.id)))] }), _jsxs("label", { className: "field", children: ["Risk threshold", _jsx("input", { type: "number", min: 0, max: 100, value: minScore, onChange: (e) => setMinScore(Number(e.target.value)) })] }), _jsxs("label", { className: "field", children: ["Body", _jsxs("select", { value: format, onChange: (e) => setFormat(e.target.value), children: [_jsx("option", { value: "json", children: "Signed JSON" }), _jsx("option", { value: "slack", children: "Slack message" })] })] }), _jsx("button", { className: "primary", type: "submit", disabled: create.busy || events.length === 0, style: { alignSelf: "flex-end" }, children: "Add webhook" })] }), _jsx("div", { className: "card", children: !hooks.data && hooks.loading ? (_jsx(Loading, {})) : hooks.data?.length === 0 ? (_jsx(Empty, { children: "No webhooks yet. Add one above to hear about bots as they are found." })) : (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Receiver" }), _jsx("th", { children: "Sends" }), _jsx("th", { className: "num", children: "Threshold" }), _jsx("th", { children: "Created" }), _jsx("th", {})] }) }), _jsx("tbody", { children: hooks.data?.map((h) => (_jsx(WebhookRow, { tenant: tenant, hook: h, open: open === h.id, onToggle: () => setOpen(open === h.id ? undefined : h.id), onChanged: hooks.reload, onSecret: setSecret }, h.id))) })] })) }), _jsx("p", { className: "muted", children: "Each delivery is a JSON POST with the event type in the Tarpit-Event header and a signature in Tarpit-Signature, made of the send time and an HMAC-SHA256 of the time and body. Slack messages carry the same signature, with one line of text as the body. The same bot is reported to a webhook at most once per quiet period, six hours by default. A failed delivery is tried again on the next round." })] }));
}
function SecretBanner({ secret, onDone }) {
    return (_jsxs("div", { className: "banner", children: [_jsx("strong", { children: "Copy this signing secret now. It will not be shown again." }), _jsx("div", { className: "secret", style: { marginTop: 6 }, children: secret.value }), secret.oldUntil && (_jsxs("div", { style: { marginTop: 6 }, children: ["Deliveries carry a signature from the old secret too until ", dateTime(secret.oldUntil), ", so update your receiver before then."] })), _jsxs("div", { className: "row", style: { marginTop: 6 }, children: [_jsx("button", { type: "button", onClick: () => void navigator.clipboard.writeText(secret.value), children: "Copy" }), _jsx("button", { type: "button", onClick: onDone, children: "Done" })] })] }));
}
// LastDeliveryLine says in a few words how the latest delivery went, so
// a receiver that started failing stands out without opening the row.
function LastDeliveryLine({ last }) {
    if (!last)
        return _jsx("div", { className: "muted", children: "Nothing sent yet" });
    const when = _jsx("span", { title: dateTime(last.at), children: ago(last.at) });
    if (last.ok)
        return _jsxs("div", { className: "muted", children: ["Last delivered ", when] });
    const why = last.error || (last.status ? `answered ${last.status}` : "failed");
    return (_jsxs("div", { style: { color: "var(--critical)" }, children: ["Last delivery failed ", when, ": ", why] }));
}
function WebhookRow({ tenant, hook, open, onToggle, onChanged, onSecret, }) {
    const [ping, setPing] = useState();
    const test = useAction(async () => {
        setPing(await api.pingWebhook(tenant, hook.id));
        onChanged();
    });
    const flip = useAction(async () => {
        await api.updateWebhook(tenant, hook.id, { disabled: !hook.disabled });
        onChanged();
    });
    const rotate = useAction(async () => {
        const r = await api.rotateWebhook(tenant, hook.id);
        onSecret({ value: r.secret, oldUntil: r.old_secret_until ?? undefined });
        onChanged();
    });
    const remove = useAction(async () => {
        await api.deleteWebhook(tenant, hook.id);
        onChanged();
    });
    const error = test.error ?? flip.error ?? rotate.error ?? remove.error;
    return (_jsxs(_Fragment, { children: [_jsxs("tr", { style: { opacity: hook.disabled ? 0.55 : 1 }, children: [_jsxs("td", { children: [_jsx("button", { type: "button", className: "link mono", onClick: onToggle, "aria-expanded": open, children: hook.url }), hook.disabled && _jsx("span", { className: "muted", children: " (paused)" }), hook.old_secret_until && (_jsxs("div", { className: "muted", children: ["Old secret also signs until ", dateTime(hook.old_secret_until)] })), _jsx(LastDeliveryLine, { last: hook.last_delivery })] }), _jsxs("td", { children: [hook.events.map((e) => EVENTS.find((x) => x.id === e)?.label ?? e).join(", "), hook.format === "slack" && _jsx("span", { className: "muted", children: " as Slack messages" })] }), _jsx("td", { className: "num", children: hook.min_score }), _jsxs("td", { title: dateTime(hook.created_at), children: [ago(hook.created_at), " ", _jsxs("span", { className: "muted", children: ["by ", hook.created_by] })] }), _jsx("td", { className: "num", children: _jsxs("div", { className: "row", style: { justifyContent: "flex-end", gap: 6 }, children: [_jsx("button", { type: "button", disabled: test.busy, onClick: () => void test.run(), children: test.busy ? "Sending…" : "Send test" }), _jsx("button", { type: "button", disabled: flip.busy, onClick: () => void flip.run(), children: hook.disabled ? "Resume" : "Pause" }), _jsx("button", { type: "button", disabled: rotate.busy, onClick: () => window.confirm("Make a new secret? The old one keeps signing beside it for a day.") && void rotate.run(), children: "New secret" }), _jsx("button", { type: "button", className: "danger", disabled: remove.busy, onClick: () => window.confirm(`Delete the webhook for ${hook.url}?`) && void remove.run(), children: "Delete" })] }) })] }), (error || ping) && (_jsx("tr", { children: _jsxs("td", { colSpan: 5, children: [_jsx(ErrorBanner, { error: error }), ping && (_jsxs("span", { className: ping.ok ? "" : "muted", children: ["Test ", ping.ok ? "delivered" : "failed", ping.status > 0 && `, receiver answered ${ping.status}`, ping.error && `: ${ping.error}`, " (", ms(ping.duration_ms), ")"] }))] }) })), open && (_jsx("tr", { children: _jsx("td", { colSpan: 5, children: _jsx(Deliveries, { tenant: tenant, hook: hook.id }) }) }))] }));
}
function Deliveries({ tenant, hook }) {
    const ds = useLoad(`deliveries:${tenant}:${hook}`, () => api.deliveries(tenant, hook), 15_000);
    if (ds.error)
        return _jsx(ErrorBanner, { error: ds.error });
    if (!ds.data)
        return _jsx(Loading, {});
    if (ds.data.length === 0)
        return _jsx(Empty, { children: "Nothing sent yet." });
    return (_jsxs("table", { children: [_jsx("thead", { children: _jsxs("tr", { children: [_jsx("th", { children: "Sent" }), _jsx("th", { children: "Event" }), _jsx("th", { className: "num", children: "Answer" }), _jsx("th", { className: "num", children: "Tries" }), _jsx("th", { className: "num", children: "Took" }), _jsx("th", { children: "Error" })] }) }), _jsx("tbody", { children: ds.data.map((d) => (_jsxs("tr", { children: [_jsx("td", { title: dateTime(d.at), children: ago(d.at) }), _jsx("td", { className: "mono", children: d.event_type }), _jsx("td", { className: "num", children: d.status || "none" }), _jsx("td", { className: "num", children: d.attempts }), _jsx("td", { className: "num", children: ms(d.duration_ms) }), _jsx("td", { className: "muted", children: d.error })] }, d.id))) })] }));
}
