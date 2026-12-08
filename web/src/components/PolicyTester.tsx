import { type FormEvent, useState } from "react";

import { api, type PolicyTestResult } from "../lib/api";
import { ActionPill } from "./charts";
import { ErrorBanner } from "./ui";

const chrome =
  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36";

// PolicyTester runs the draft in the editor, or the live policy when the
// draft does not parse, on a request described by hand.
export function PolicyTester({ tenant, draft }: { tenant: string; draft: string }) {
  const [method, setMethod] = useState("GET");
  const [path, setPath] = useState("/api/products/1");
  const [ua, setUA] = useState(chrome);
  const [https, setHTTPS] = useState(true);
  const [rate, setRate] = useState("10");
  const [risk, setRisk] = useState("0");
  const [session, setSession] = useState(true);
  const [canary, setCanary] = useState(false);
  const [result, setResult] = useState<{ r: PolicyTestResult; draft: boolean }>();
  const [error, setError] = useState<string>();

  async function run(e: FormEvent) {
    e.preventDefault();
    setError(undefined);
    let policy: unknown;
    try {
      policy = JSON.parse(draft);
    } catch {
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
    } catch (err) {
      setResult(undefined);
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  const r = result?.r;
  return (
    <form className="card stack" onSubmit={(e) => void run(e)}>
      <h2 style={{ margin: 0 }}>Try a request</h2>
      <div className="muted">
        Runs the policy in the editor on one request. The proxy would also know the client&apos;s rate and score from
        live traffic, so set those by hand.
      </div>
      <div className="row">
        <label className="field" style={{ flex: "0 0 110px" }}>
          Method
          <select value={method} onChange={(e) => setMethod(e.target.value)}>
            {["GET", "POST", "PUT", "DELETE"].map((m) => (
              <option key={m}>{m}</option>
            ))}
          </select>
        </label>
        <label className="field" style={{ flex: 1 }}>
          Path
          <input className="mono" value={path} onChange={(e) => setPath(e.target.value)} />
        </label>
      </div>
      <label className="field">
        User agent
        <input className="mono" value={ua} onChange={(e) => setUA(e.target.value)} />
      </label>
      <div className="row">
        <label className="field" style={{ flex: 1 }}>
          Requests per minute
          <input type="number" min={0} value={rate} onChange={(e) => setRate(e.target.value)} />
        </label>
        <label className="field" style={{ flex: 1 }}>
          Risk score
          <input type="number" min={0} max={100} value={risk} onChange={(e) => setRisk(e.target.value)} />
        </label>
      </div>
      <div className="row">
        <label>
          <input type="checkbox" checked={https} onChange={(e) => setHTTPS(e.target.checked)} /> Over HTTPS
        </label>
        <label>
          <input type="checkbox" checked={session} onChange={(e) => setSession(e.target.checked)} /> Has a session cookie
        </label>
        <label>
          <input type="checkbox" checked={canary} onChange={(e) => setCanary(e.target.checked)} /> Asked for a canary record
        </label>
      </div>
      <div className="row">
        <button type="submit">Run</button>
      </div>
      <ErrorBanner error={error} />
      {r && (
        <div className="stack" aria-live="polite">
          <div className="row">
            <ActionPill action={r.over_limit ? "throttle" : r.action} />
            <span>
              {r.over_limit ? "Over the rate limit, answered 429" : r.action === "throttle" ? "Under the rate limit, forwarded" : ""}
            </span>
          </div>
          <div>
            Decided by <span className="mono">{r.rule || "the default"}</span>
            {result?.draft ? " in the draft." : ` in live version ${r.policy_version}.`}
          </div>
          {r.monitored_rule && (
            <div>
              Monitored rule <span className="mono">{r.monitored_rule}</span> matched too, without acting.
            </div>
          )}
          <div className="muted">
            {r.contradictions.length > 0
              ? `Contradicts its claimed browser: ${r.contradictions.join(", ")}.`
              : "Nothing contradicts its claimed browser."}
          </div>
        </div>
      )}
    </form>
  );
}
