import { useEffect, useState } from "react";
import { useParams } from "react-router";

import { Diff } from "../components/Diff";
import { useShell } from "../components/Layout";
import { PolicyTester } from "../components/PolicyTester";
import { ErrorBanner, Loading, PageHead } from "../components/ui";
import { api, ApiError, atLeast } from "../lib/api";
import { ago, dateTime } from "../lib/format";
import { useLoad } from "../lib/hooks";

// The server sets the version, so the editor leaves it out.
function pretty(p: Record<string, unknown>): string {
  const { version: _version, ...rest } = p;
  return JSON.stringify(rest, null, 2);
}

// Policy shows the active policy, lets admins edit and publish it with
// live validation, and lists every past version with a rollback button.
export function Policy() {
  const { tenant = "" } = useParams();
  const { role } = useShell();
  const canEdit = atLeast(role, "admin");
  const current = useLoad(`policy:${tenant}`, () => api.policy(tenant));
  const history = useLoad(`history:${tenant}`, () => api.policyHistory(tenant));

  const [text, setText] = useState("");
  const [baseEtag, setBaseEtag] = useState<string | null>(null);
  const [problems, setProblems] = useState<string[]>([]);
  const [status, setStatus] = useState<string>();
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [viewing, setViewing] = useState<{ version: number; text: string }>();
  const [reviewing, setReviewing] = useState(false);

  // Load the editor from the server whenever the active version changes.
  useEffect(() => {
    if (!current.data) return;
    setText(pretty(current.data.data));
    setBaseEtag(current.data.etag);
  }, [current.data]);

  const dirty = current.data !== undefined && text !== pretty(current.data.data);

  // Check the draft a moment after typing stops.
  useEffect(() => {
    if (!dirty) {
      setProblems([]);
      return;
    }
    const id = window.setTimeout(() => {
      try {
        JSON.parse(text);
      } catch (e) {
        setProblems([`Not valid JSON: ${(e as Error).message}`]);
        return;
      }
      api
        .validatePolicy(tenant, text)
        .then((r) => setProblems(r.valid ? [] : r.errors))
        .catch(() => setProblems([]));
    }, 400);
    return () => window.clearTimeout(id);
  }, [text, dirty, tenant]);

  async function publish() {
    setBusy(true);
    setError(undefined);
    setStatus(undefined);
    try {
      const r = await api.publishPolicy(tenant, text, baseEtag);
      setStatus(`Published version ${String(r.data.version)}. Proxies pick it up within seconds.`);
      current.reload();
      history.reload();
    } catch (e) {
      if (e instanceof ApiError && e.status === 412) {
        setError("Someone else published a newer version while you were editing. Reload to see it, then apply your change again.");
      } else {
        setError(e instanceof Error ? e.message : String(e));
      }
    } finally {
      setBusy(false);
    }
  }

  async function view(version: number) {
    setError(undefined);
    try {
      setViewing({ version, text: pretty(await api.policyVersion(tenant, version)) });
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }

  async function rollback(version: number) {
    if (!window.confirm(`Publish version ${version} again as the newest version?`)) return;
    setBusy(true);
    setError(undefined);
    try {
      const r = await api.rollback(tenant, version);
      setStatus(`Rolled back. Version ${version} is live again as version ${String(r.data.version)}.`);
      setViewing(undefined);
      current.reload();
      history.reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  const version = current.data?.data.version as number | undefined;
  const observing = current.data?.data.observe === true;
  return (
    <div className="stack">
      <PageHead title="Policy" sub={version ? `Version ${version} is live` : undefined}>
        {canEdit && (
          <>
            <button type="button" disabled={!dirty || busy} onClick={() => current.data && setText(pretty(current.data.data))}>
              Discard changes
            </button>
            <button type="button" disabled={!dirty} onClick={() => setReviewing((r) => !r)} aria-pressed={reviewing && dirty}>
              {reviewing && dirty ? "Hide changes" : "Review changes"}
            </button>
            <button type="button" className="primary" disabled={!dirty || busy || problems.length > 0} onClick={() => void publish()}>
              {busy ? "Publishing…" : "Publish"}
            </button>
          </>
        )}
      </PageHead>
      <ErrorBanner error={error ?? current.error} />
      {observing && (
        <div className="banner warn">
          This policy is observing: every request is forwarded, and the overview lists what each rule would have done. Remove
          observe and publish to start acting.
        </div>
      )}
      {status && <div className="banner">{status}</div>}
      {reviewing && dirty && current.data && (
        <div className="card">
          <Diff from={pretty(current.data.data)} to={text} fromName={`live version ${String(version)}`} toName="your draft" />
        </div>
      )}
      <div className="grid-2" style={{ gridTemplateColumns: "2fr 1fr", alignItems: "start" }}>
        <div className="card stack">
          {!current.data && current.loading ? (
            <Loading />
          ) : (
            <textarea
              className="code"
              spellCheck={false}
              readOnly={!canEdit}
              value={text}
              onChange={(e) => setText(e.target.value)}
              aria-label="Policy JSON"
            />
          )}
          {problems.length > 0 && (
            <div className="banner warn">
              <strong>This draft cannot be published yet:</strong>
              <ul style={{ margin: "4px 0 0", paddingLeft: 18 }}>
                {problems.map((p) => (
                  <li key={p}>{p}</li>
                ))}
              </ul>
            </div>
          )}
          <div className="muted">
            Rules are checked from top to bottom and the first match wins. Actions are allow, throttle, block, tarpit and
            deceive. A rule can match on path_prefix, methods, user_agent_regex, cidrs, missing_headers,
            contradictions, min_contradictions, drops_session, no_session, follows_canary,
            min_requests_per_minute, min_ip_requests_per_minute and min_risk_score.
            Throttle takes rate_limit_per_minute per client, ip_rate_limit_per_minute per address, or both. A
            session block turns on signed session cookies, which drops_session and no_session need; grace_seconds is
            how long a new client has to send its cookie back before drops_session matches, while no_session has no
            grace and suits API paths that pages call only after waiting for window.tarpitSession, and proof_of_work_bits makes clients earn the cookie by solving a
            challenge in the page. See docs/sessions.md. Set monitor to true on a rule to try it out: it only records
            what it matches, shown on the overview, and the rules after it decide.
          </div>
        </div>
        <div className="card">
          <h2>History</h2>
          <ErrorBanner error={history.error} />
          <table>
            <tbody>
              {history.data?.map((r) => (
                <tr key={r.version}>
                  <td>
                    <strong>v{r.version}</strong>
                    {r.version === version && <span className="muted"> live</span>}
                    <div className="muted" title={dateTime(r.created_at)}>
                      {r.author}, {ago(r.created_at)}
                    </div>
                  </td>
                  <td className="num">
                    <button type="button" className="link" onClick={() => void view(r.version)}>
                      View
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
      <PolicyTester tenant={tenant} draft={text} />
      {viewing && (
        <div className="card stack">
          <div className="page-head" style={{ marginBottom: 0 }}>
            <h2 style={{ margin: 0 }}>Version {viewing.version}</h2>
            <div className="row">
              {canEdit && viewing.version !== version && (
                <button type="button" disabled={busy} onClick={() => void rollback(viewing.version)}>
                  Roll back to this version
                </button>
              )}
              <button type="button" onClick={() => setViewing(undefined)}>
                Close
              </button>
            </div>
          </div>
          {current.data && viewing.version !== version && (
            <Diff
              from={pretty(current.data.data)}
              to={viewing.text}
              fromName={`live version ${String(version)}`}
              toName={`version ${viewing.version}`}
            />
          )}
          <textarea className="code" readOnly value={viewing.text} aria-label={`Policy version ${viewing.version}`} />
        </div>
      )}
    </div>
  );
}
