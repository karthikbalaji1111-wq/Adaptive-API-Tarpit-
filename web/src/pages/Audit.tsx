import { useCallback, useEffect, useState, type FormEvent } from "react";
import { Link, useParams, useSearchParams } from "react-router";

import { useShell } from "../components/Layout";
import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api, atLeast, type AuditEntry, type Sighting } from "../lib/api";
import { ago, dateTime } from "../lib/format";
import { useLoad } from "../lib/hooks";

// AuditLog lists every change made to this tenant, newest first, with
// paging back in time. Admins can download the whole log.
export function AuditLog() {
  const { tenant = "" } = useParams();
  const { role } = useShell();
  const first = useLoad(`audit:${tenant}`, () => api.audit(tenant));
  const [older, setOlder] = useState<AuditEntry[]>([]);
  const [more, setMore] = useState(true);
  const [error, setError] = useState<string>();

  const rows = [...(first.data ?? []), ...older];
  async function loadMore() {
    const last = rows[rows.length - 1];
    if (!last) return;
    try {
      const page = await api.audit(tenant, last.id);
      setOlder((o) => [...o, ...page]);
      setMore(page.length === 100);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }

  return (
    <div className="stack">
      <PageHead title="Audit log" sub="Every change to this tenant, and who made it">
        {atLeast(role, "admin") && (
          <a className="button" href={api.auditExportURL(tenant)} download>
            Download all
          </a>
        )}
      </PageHead>
      <ErrorBanner error={first.error ?? error} />
      <div className="card">
        {!first.data && first.loading ? (
          <Loading />
        ) : rows.length === 0 ? (
          <Empty>Nothing recorded yet.</Empty>
        ) : (
          <table>
            <thead>
              <tr>
                <th>When</th>
                <th>Who</th>
                <th>What</th>
                <th>Details</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((e) => (
                <tr key={e.id}>
                  <td title={dateTime(e.at)} style={{ whiteSpace: "nowrap" }}>
                    {ago(e.at)}
                  </td>
                  <td>{e.actor}</td>
                  <td>
                    <span className="mono">{e.action}</span>
                    {e.target && <div className="muted mono">{e.target}</div>}
                  </td>
                  <td className="mono muted" style={{ wordBreak: "break-all" }}>
                    {JSON.stringify(e.details)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {first.data?.length === 100 && more && (
          <div className="row" style={{ justifyContent: "center", marginTop: 12 }}>
            <button type="button" onClick={() => void loadMore()}>
              Load older entries
            </button>
          </div>
        )}
      </div>
    </div>
  );
}

// CanaryLookup answers: this fake value turned up somewhere, who took it?
// A link can carry the id as ?token=, and then it is looked up at once.
export function CanaryLookup() {
  const { tenant = "" } = useParams();
  const [params] = useSearchParams();
  const linked = params.get("token") ?? "";
  const [token, setToken] = useState(linked);
  const [found, setFound] = useState<Sighting>();
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);

  const lookup = useCallback(
    async (id: string) => {
      setBusy(true);
      setError(undefined);
      setFound(undefined);
      try {
        setFound(await api.canary(tenant, id.trim()));
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(false);
      }
    },
    [tenant],
  );

  useEffect(() => {
    if (linked) {
      setToken(linked);
      void lookup(linked);
    }
  }, [linked, lookup]);

  function submit(e: FormEvent) {
    e.preventDefault();
    void lookup(token);
  }

  return (
    <div className="stack">
      <PageHead title="Canary lookup" sub="Find out which client received a planted record" />
      <div className="card stack">
        <p className="muted" style={{ margin: 0 }}>
          Every faked list carries one planted record with an id tied to the client that received it. If that id shows up in
          a competitor's catalog, a price feed or a data dump, paste it here. Lookups are recorded in the audit log.
        </p>
        <form className="row" onSubmit={submit}>
          <input required value={token} onChange={(e) => setToken(e.target.value)} placeholder="for example 734218650" aria-label="Canary id" />
          <button className="primary" type="submit" disabled={busy}>
            Look up
          </button>
        </form>
        <ErrorBanner error={error} />
        {found && (
          <table>
            <tbody>
              <tr>
                <th>Client</th>
                <td>
                  <Link className="mono" to={`/t/${tenant}/clients/${found.client_id}`}>
                    {found.client_id}
                  </Link>
                </td>
              </tr>
              <tr>
                <th>IP address</th>
                <td className="mono">{found.ip}</td>
              </tr>
              <tr>
                <th>Route</th>
                <td className="mono">{found.route}</td>
              </tr>
              <tr>
                <th>First handed out</th>
                <td>{dateTime(found.first_seen)}</td>
              </tr>
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}
