import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";

import { ACTIONS, ActionPill, RiskBar, ScoreLine } from "../components/charts";
import { Empty, ErrorBanner, Loading, PageHead, Segmented, Tile, WINDOWS, type WindowValue } from "../components/ui";
import { api, type CanaryHit, type Chain, type Cohort } from "../lib/api";
import { addresses, ago, bytes, canaryIn, clock, count, dateTime, ms, percent } from "../lib/format";
import { useLoad } from "../lib/hooks";

// Clients lists the riskiest and busiest clients.
export function Clients() {
  const { tenant = "" } = useParams();
  const navigate = useNavigate();
  const [win, setWin] = useState<WindowValue>("1h");
  const [filter, setFilter] = useState("");
  const list = useLoad(`clients:${tenant}:${win}`, () => api.clients(tenant, win), 15_000);
  const chains = useLoad(`chains:${tenant}:${win}`, () => api.chains(tenant, win), 15_000);
  const cohorts = useLoad(`cohorts:${tenant}:${win}`, () => api.cohorts(tenant, win), 30_000);
  const canaries = useLoad(`canaries:${tenant}:${win}`, () => api.canaryHits(tenant, win), 30_000);

  const q = filter.trim().toLowerCase();
  const rows = (list.data ?? []).filter(
    (c) => !q || c.client_id.includes(q) || c.ip.includes(q) || c.user_agent.toLowerCase().includes(q),
  );

  return (
    <div className="stack">
      <PageHead title="Clients" sub="Riskiest first, then busiest">
        <input placeholder="Filter by id, IP or user agent" value={filter} onChange={(e) => setFilter(e.target.value)} />
        <Segmented label="Time range" options={WINDOWS} value={win} onChange={setWin} />
      </PageHead>
      <ErrorBanner error={list.error ?? chains.error ?? cohorts.error ?? canaries.error} />
      {canaries.data && canaries.data.length > 0 && <CanaryHits tenant={tenant} hits={canaries.data} />}
      {chains.data && chains.data.length > 0 && <LinkedCrawls tenant={tenant} chains={chains.data} />}
      {cohorts.data && cohorts.data.length > 0 && <SharedFingerprints cohorts={cohorts.data} />}
      {!list.data && list.loading && <Loading />}
      {list.data && (
        <div className="card">
          {rows.length === 0 ? (
            <Empty>No clients match.</Empty>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>Risk</th>
                  <th>Client</th>
                  <th>Why</th>
                  <th>Handled as</th>
                  <th className="num">Requests</th>
                  <th className="num">Last seen</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((c) => (
                  <tr key={c.client_id} className="clickable" onClick={() => navigate(`/t/${tenant}/clients/${c.client_id}`)}>
                    <td style={{ width: 150 }}>
                      <RiskBar score={c.risk_score} />
                    </td>
                    <td>
                      <Link to={`/t/${tenant}/clients/${c.client_id}`} className="mono" onClick={(e) => e.stopPropagation()}>
                        {c.client_id.slice(0, 12)}
                      </Link>
                      <div className="muted mono">{c.ip}</div>
                      <div className="muted" style={{ maxWidth: 260, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                        {c.user_agent || "no user agent"}
                      </div>
                    </td>
                    <td className="muted" style={{ maxWidth: 280 }}>
                      {c.reasons.length ? c.reasons.join("; ") : "nothing unusual"}
                    </td>
                    <td>
                      <div className="row" style={{ gap: 4 }}>
                        {ACTIONS.filter((a) => (c.by_action[a] ?? 0) > 0).map((a) => (
                          <ActionPill key={a} action={a} n={c.by_action[a] ?? 0} />
                        ))}
                      </div>
                    </td>
                    <td className="num">{count(c.requests)}</td>
                    <td className="num">{ago(c.last_seen)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </div>
  );
}

// LinkedCrawls shows groups of addresses that passed one crawl between
// them. Each address looks quiet alone; together they are one bot.
function LinkedCrawls({ tenant, chains }: { tenant: string; chains: Chain[] }) {
  return (
    <div className="card">
      <h2>Linked crawls</h2>
      <div className="muted" style={{ marginBottom: 8 }}>
        Addresses that picked up a crawl exactly where another address stopped, the way a rotating botnet works.
      </div>
      <table>
        <thead>
          <tr>
            <th>Peak risk</th>
            <th className="num">Addresses</th>
            <th>Seen from</th>
            <th>Riskiest members</th>
            <th className="num">Last seen</th>
          </tr>
        </thead>
        <tbody>
          {chains.map((ch) => (
            <tr key={ch.chain_id}>
              <td style={{ width: 150 }}>
                <RiskBar score={ch.peak_risk} />
              </td>
              <td className="num">{count(ch.clients)}</td>
              <td className="mono muted" style={{ maxWidth: 280 }}>
                {addresses(ch.members.map((m) => m.ip))}
              </td>
              <td>
                <div className="row" style={{ gap: 6, flexWrap: "wrap" }}>
                  {ch.members.slice(0, 5).map((m) => (
                    <Link key={m.client_id} to={`/t/${tenant}/clients/${m.client_id}`} className="mono">
                      {m.client_id.slice(0, 8)}
                    </Link>
                  ))}
                </div>
              </td>
              <td className="num">{ago(ch.last_seen)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// CanaryHits lists requests for records that exist only in fake data. No
// person is ever served one, so every row here is a crawler following
// what it took. The canary lookup page says who it was first served to.
function CanaryHits({ tenant, hits }: { tenant: string; hits: CanaryHit[] }) {
  return (
    <div className="card">
      <h2>Canary hits</h2>
      <div className="muted" style={{ marginBottom: 8 }}>
        Requests for a record that only exists in fake data this API served. Look up the id on the{" "}
        <Link to={`/t/${tenant}/canaries`}>canary page</Link> to see who it was first served to.
      </div>
      <table>
        <thead>
          <tr>
            <th>When</th>
            <th>Client</th>
            <th>Asked for</th>
            <th>Handled as</th>
          </tr>
        </thead>
        <tbody>
          {hits.map((h) => (
            <tr key={`${h.ts}|${h.client_id}|${h.path}`}>
              <td title={dateTime(h.ts)}>{ago(h.ts)}</td>
              <td>
                <Link to={`/t/${tenant}/clients/${h.client_id}`} className="mono">
                  {h.client_id.slice(0, 12)}
                </Link>
                <div className="muted">{h.ip}</div>
              </td>
              <td className="mono">
                {h.path}
                {canaryIn(h.path) && (
                  <div>
                    <Link to={`/t/${tenant}/canaries?token=${encodeURIComponent(canaryIn(h.path))}`}>Who was it served to?</Link>
                  </div>
                )}
              </td>
              <td>
                <ActionPill action={h.action} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// SharedFingerprints lists the exact fingerprints seen from the most
// addresses. A popular browser version shows up here too, so the numbers
// to compare are requests per address and how much was not just allowed.
function SharedFingerprints({ cohorts }: { cohorts: Cohort[] }) {
  return (
    <div className="card">
      <h2>Shared fingerprints</h2>
      <div className="muted" style={{ marginBottom: 8 }}>
        Clients with the same TLS handshake, headers and user agent. Real browsers of one version share a fingerprint
        too; a crawl through a proxy pool shows as many addresses with only a few requests each.
      </div>
      <table>
        <thead>
          <tr>
            <th>Peak risk</th>
            <th>Fingerprint</th>
            <th className="num">Addresses</th>
            <th className="num">Requests per address</th>
            <th className="num">Pages</th>
            <th className="num">Not allowed</th>
            <th className="num">Last seen</th>
          </tr>
        </thead>
        <tbody>
          {cohorts.map((co) => (
            <tr key={`${co.tls_hash}|${co.header_shape}|${co.user_agent}`}>
              <td style={{ width: 150 }}>
                <RiskBar score={co.peak_risk} />
              </td>
              <td>
                <div style={{ maxWidth: 300, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                  {co.user_agent || "no user agent"}
                </div>
                <div className="muted mono">
                  {co.tls_hash || "no TLS fingerprint"} · {co.header_shape}
                </div>
              </td>
              <td className="num">{count(co.addresses)}</td>
              <td className="num">{(co.requests / Math.max(co.addresses, 1)).toFixed(1)}</td>
              <td className="num">{count(co.paths)}</td>
              <td className="num">{percent(co.acted_share * co.requests, co.requests)}</td>
              <td className="num">{ago(co.last_seen)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// ClientView shows one client: who it looks like, how its score moved,
// and its latest requests.
export function ClientView() {
  const { tenant = "", client = "" } = useParams();
  const d = useLoad(`client:${tenant}:${client}`, () => api.client(tenant, client), 15_000);
  const c = d.data;

  return (
    <div className="stack">
      <PageHead title={`Client ${client.slice(0, 12)}`} sub={<Link to={`/t/${tenant}/clients`}>Back to clients</Link>} />
      <ErrorBanner error={d.error} />
      {!c && d.loading && <Loading />}
      {c && (
        <>
          <div className="tiles">
            <Tile label="Risk score now" value={Math.round(c.risk_score)} sub={`peak ${Math.round(c.peak_risk)}`} />
            <Tile label="Requests, last 24h" value={count(c.requests)} sub={`since ${dateTime(c.first_seen)}`} />
            <Tile label="Last IP" value={<span className="mono" style={{ fontSize: 18 }}>{c.ip}</span>} sub={`seen ${ago(c.last_seen)}`} />
            <Tile
              label="Fingerprint"
              value={<span className="mono" style={{ fontSize: 14 }}>{c.tls_hash || "no JA4"}</span>}
              sub={<span className="mono">headers {c.header_shape || "unknown"}</span>}
            />
          </div>
          <div className="card">
            <h2>Why it scored this way</h2>
            {c.reasons.length ? (
              <ul style={{ margin: 0, paddingLeft: 18 }}>
                {c.reasons.map((r) => (
                  <li key={r}>{r}</li>
                ))}
              </ul>
            ) : (
              <div className="muted">The scorer found nothing unusual about this client.</div>
            )}
            <div className="muted" style={{ marginTop: 8 }}>
              User agent: {c.user_agent || "none"}
            </div>
            {c.contradictions.length > 0 && (
              <div className="muted" style={{ marginTop: 4 }}>
                Does not match that browser: <span className="mono">{c.contradictions.join(", ")}</span>
              </div>
            )}
          </div>
          <div className="card">
            <h2>Risk score over time</h2>
            {c.scores.length < 2 ? <Empty>Not enough scores yet to draw a trend.</Empty> : <ScoreLine points={c.scores} />}
          </div>
          <div className="card">
            <h2>Latest requests</h2>
            <table>
              <thead>
                <tr>
                  <th>Time</th>
                  <th>Request</th>
                  <th>Action</th>
                  <th>Rule</th>
                  <th className="num">Status</th>
                  <th className="num">Risk</th>
                  <th className="num">Rate/min</th>
                  <th className="num">Took</th>
                  <th className="num">Sent</th>
                </tr>
              </thead>
              <tbody>
                {c.events.map((e, i) => (
                  <tr key={`${e.ts}-${i}`}>
                    <td className="num">{clock(e.ts, true)}</td>
                    <td className="mono" style={{ maxWidth: 320, wordBreak: "break-all" }}>
                      {e.method} {e.path}
                    </td>
                    <td>
                      <ActionPill action={e.action} />
                    </td>
                    <td className="mono">
                      {e.rule || "default"}
                      {e.monitored_rule && (
                        <div className="muted" title="A rule in monitor mode matched this request but did not act">
                          monitor: {e.monitored_rule}
                        </div>
                      )}
                    </td>
                    <td className="num">{e.status}</td>
                    <td className="num">{Math.round(e.risk_score)}</td>
                    <td className="num">{Math.round(e.rate_per_minute)}</td>
                    <td className="num">{ms(e.duration_ms)}</td>
                    <td className="num">{bytes(e.bytes_out)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  );
}
