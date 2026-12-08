import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { useState } from "react";
import { api } from "../lib/api";
import { ActionPill } from "./charts";
import { ErrorBanner } from "./ui";
const chrome = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36";
// PolicyTester runs the draft in the editor, or the live policy when the
// draft does not parse, on a request described by hand.
export function PolicyTester({ tenant, draft }) {
    const [method, setMethod] = useState("GET");
    const [path, setPath] = useState("/api/products/1");
    const [ua, setUA] = useState(chrome);
    const [https, setHTTPS] = useState(true);
    const [rate, setRate] = useState("10");
    const [risk, setRisk] = useState("0");
    const [session, setSession] = useState(true);
    const [canary, setCanary] = useState(false);
    const [result, setResult] = useState();
    const [error, setError] = useState();
    async function run(e) {
        e.preventDefault();
        setError(undefined);
        let policy;
        try {
            policy = JSON.parse(draft);
        }
        catch {
            policy = undefined;
        }
        try {
            const r = await api.testPolicy(tenant, {
                policy,
                request: {
                    method,
                    path,
                    https,
                    headers: { "User-Agent": ua, Accept: "application/json" },
                    requests_per_minute: Number(rate) || 0,
                    risk_score: Number(risk) || 0,
                    has_session: session,
                    client_age_seconds: 60,
                    follows_canary: canary,
                },
            });
            setResult({ r, draft: policy !== undefined });
        }
        catch (err) {
            setResult(undefined);
            setError(err instanceof Error ? err.message : String(err));
        }
    }
    const r = result?.r;
    return (_jsxs("form", { className: "card stack", onSubmit: (e) => void run(e), children: [_jsx("h2", { style: { margin: 0 }, children: "Try a request" }), _jsx("div", { className: "muted", children: "Runs the policy in the editor on one request. The proxy would also know the client's rate and score from live traffic, so set those by hand." }), _jsxs("div", { className: "row", children: [_jsxs("label", { className: "field", style: { flex: "0 0 110px" }, children: ["Method", _jsx("select", { value: method, onChange: (e) => setMethod(e.target.value), children: ["GET", "POST", "PUT", "DELETE"].map((m) => (_jsx("option", { children: m }, m))) })] }), _jsxs("label", { className: "field", style: { flex: 1 }, children: ["Path", _jsx("input", { className: "mono", value: path, onChange: (e) => setPath(e.target.value) })] })] }), _jsxs("label", { className: "field", children: ["User agent", _jsx("input", { className: "mono", value: ua, onChange: (e) => setUA(e.target.value) })] }), _jsxs("div", { className: "row", children: [_jsxs("label", { className: "field", style: { flex: 1 }, children: ["Requests per minute", _jsx("input", { type: "number", min: 0, value: rate, onChange: (e) => setRate(e.target.value) })] }), _jsxs("label", { className: "field", style: { flex: 1 }, children: ["Risk score", _jsx("input", { type: "number", min: 0, max: 100, value: risk, onChange: (e) => setRisk(e.target.value) })] })] }), _jsxs("div", { className: "row", children: [_jsxs("label", { children: [_jsx("input", { type: "checkbox", checked: https, onChange: (e) => setHTTPS(e.target.checked) }), " Over HTTPS"] }), _jsxs("label", { children: [_jsx("input", { type: "checkbox", checked: session, onChange: (e) => setSession(e.target.checked) }), " Has a session cookie"] }), _jsxs("label", { children: [_jsx("input", { type: "checkbox", checked: canary, onChange: (e) => setCanary(e.target.checked) }), " Asked for a canary record"] })] }), _jsx("div", { className: "row", children: _jsx("button", { type: "submit", children: "Run" }) }), _jsx(ErrorBanner, { error: error }), r && (_jsxs("div", { className: "stack", "aria-live": "polite", children: [_jsxs("div", { className: "row", children: [_jsx(ActionPill, { action: r.over_limit ? "throttle" : r.action }), _jsx("span", { children: r.over_limit ? "Over the rate limit, answered 429" : r.action === "throttle" ? "Under the rate limit, forwarded" : "" })] }), _jsxs("div", { children: ["Decided by ", _jsx("span", { className: "mono", children: r.rule || "the default" }), result?.draft ? " in the draft." : ` in live version ${r.policy_version}.`] }), r.monitored_rule && (_jsxs("div", { children: ["Monitored rule ", _jsx("span", { className: "mono", children: r.monitored_rule }), " matched too, without acting."] })), _jsx("div", { className: "muted", children: r.contradictions.length > 0
                            ? `Contradicts its claimed browser: ${r.contradictions.join(", ")}.`
                            : "Nothing contradicts its claimed browser." })] }))] }));
}
