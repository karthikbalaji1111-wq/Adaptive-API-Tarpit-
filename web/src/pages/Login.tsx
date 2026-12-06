import { useState, type FormEvent } from "react";
import { Navigate, useSearchParams } from "react-router";

import { ErrorBanner } from "../components/ui";
import { api } from "../lib/api";
import { useLoad } from "../lib/hooks";
import { useSession } from "../lib/session";

// Reasons the SSO callback can send back, in plain words.
const ssoErrors: Record<string, string> = {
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

  if (me) return <Navigate to={next.startsWith("/") && !next.startsWith("//") ? next : "/"} replace />;

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      await signIn(email, password);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="login">
      <div className="card stack">
        <div>
          <h1>Sign in</h1>
          <div className="muted">Adaptive API Tarpit</div>
        </div>
        <ErrorBanner error={error} />
        <form className="stack" onSubmit={submit}>
          <label className="field">
            Email
            <input type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
          </label>
          <label className="field">
            Password
            <input
              type="password"
              autoComplete="current-password"
              required
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </label>
          <button className="primary" type="submit" disabled={busy}>
            {busy ? "Signing in…" : "Sign in"}
          </button>
        </form>
        {cfg.data?.sso && (
          <a className="button" style={{ textAlign: "center" }} href={`/v1/auth/oidc/login?next=${encodeURIComponent(next)}`}>
            Continue with {cfg.data.sso_label ?? "single sign-on"}
          </a>
        )}
      </div>
    </div>
  );
}
