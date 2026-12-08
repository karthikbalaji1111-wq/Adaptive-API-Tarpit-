import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { useState } from "react";
import { Navigate, useSearchParams } from "react-router";
import { ErrorBanner } from "../components/ui";
import { api } from "../lib/api";
import { useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";
// Reasons the SSO callback can send back, in plain words.
const ssoErrors = {
    expired: "The sign in attempt expired. Please try again.",
    state: "The sign in attempt did not match. Please try again.",
    provider: "Your identity provider refused the sign in.",
    exchange: "Could not finish signing in with your identity provider.",
    token: "Your identity provider sent a token we could not verify.",
    unverified: "Your email address is not verified with your identity provider.",
    "not-invited": "This account has not been invited. Ask an owner to add you.",
    disabled: "This account is disabled.",
};
export function Login() {
    const { me, signIn } = useSession();
    const [params] = useSearchParams();
    const cfg = useLoad("auth-config", api.authConfig);
    const [email, setEmail] = useState("");
    const [password, setPassword] = useState("");
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState(ssoErrors[params.get("error") ?? ""]);
    const next = params.get("next") ?? "/";
    if (me)
        return _jsx(Navigate, { to: next.startsWith("/") && !next.startsWith("//") ? next : "/", replace: true });
    async function submit(e) {
        e.preventDefault();
        setBusy(true);
        setError(undefined);
        try {
            await signIn(email, password);
        }
        catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        }
        finally {
            setBusy(false);
        }
    }
    return (_jsx("div", { className: "login", children: _jsxs("div", { className: "card stack", children: [_jsxs("div", { children: [_jsx("h1", { children: "Sign in" }), _jsx("div", { className: "muted", children: "Adaptive API Tarpit" })] }), _jsx(ErrorBanner, { error: error }), _jsxs("form", { className: "stack", onSubmit: submit, children: [_jsxs("label", { className: "field", children: ["Email", _jsx("input", { type: "email", autoComplete: "username", required: true, value: email, onChange: (e) => setEmail(e.target.value) })] }), _jsxs("label", { className: "field", children: ["Password", _jsx("input", { type: "password", autoComplete: "current-password", required: true, value: password, onChange: (e) => setPassword(e.target.value) })] }), _jsx("button", { className: "primary", type: "submit", disabled: busy, children: busy ? "Signing in…" : "Sign in" })] }), cfg.data?.sso && (_jsxs("a", { className: "button", style: { textAlign: "center" }, href: `/v1/auth/oidc/login?next=${encodeURIComponent(next)}`, children: ["Continue with ", cfg.data.sso_label ?? "single sign-on"] }))] }) }));
}
