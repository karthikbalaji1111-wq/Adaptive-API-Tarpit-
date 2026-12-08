import { useState } from "react";
import { Link, useParams } from "react-router";

import { ACTIONS, ActionPill, Legend, StackedBars } from "../components/charts";
import { Empty, ErrorBanner, Loading, PageHead, Segmented, Tile, WINDOWS, type WindowValue } from "../components/ui";
import { api } from "../lib/api";
import { count, ms, percent } from "../lib/format";
import { useLoad } from "../lib/hooks";

const VIEWS = [
  { value: "all", label: "All traffic" },
  { value: "stopped", label: "Stopped only" },
] as const;

// Overview is the headline view of one tenant: how much traffic, how much
// of it was stopped and how, and which rules did the stopping.
export function Overview() {
  const { tenant = "" } = useParams();
  const [win, setWin] = useState<WindowValue>("1h");
  const [view, setView] = useState<"all" | "stopped">("all");
  const [table, setTable] = useState(false);
  const o = useLoad(`overview:${tenant}:${win}`, () => api.overview(tenant, win), 10_000);

  const shown = view === "all" ? ACTIONS : ACTIONS.filter((a) => a !== "allow");
  const d = o.data;
  const stopped = d ? d.requests - (d.by_action.allow ?? 0) : 0;

  return (
    <div className="stack">
      <PageHead title="Overview" sub="Refreshes every 10 seconds">
        <Segmented label="Time range" options={WINDOWS} value={win} onChange={setWin} />
      </PageHead>
      <ErrorBanner error={o.error} />
      {!d && o.loading && <Loading />}
      {d && (
        <>
          <div className="tiles">
            <Tile label="Requests" value={count(d.requests)} sub={`in the last ${win === "168h" ? "7 days" : win}`} />
            <Tile label="Clients" value={count(d.clients)} sub="distinct fingerprints" />
            <Tile label="Not simply allowed" value={percent(stopped, d.requests)} sub={`${count(stopped)} requests`} />
            <Tile
              label="Canary hits"
              value={count(d.canary_hits)}
              sub={d.canary_hits > 0 ? <Link to={`/t/${tenant}/clients`}>crawlers following fake data</Link> : "no fake records followed"}
            />
            <Tile
              label="Added latency, p95"
              value={ms(d.latency_p95_ms)}
              sub={`p50 ${ms(d.latency_p50_ms)}, p99 ${ms(d.latency_p99_ms)}`}
            />
          </div>

          <div className="card stack">
            <div className="page-head" style={{ marginBottom: 0 }}>
              <h2 style={{ margin: 0 }}>Requests by action</h2>
              <div className="row">
                <Segmented label="Traffic shown" options={VIEWS} value={view} onChange={setView} />
                <button type="button" onClick={() => setTable((v) => !v)}>
                  {table ? "Show chart" : "Show table"}
                </button>
              </div>
            </div>
            <Legend items={shown} />
            {d.requests === 0 ? (
              <Empty>No traffic in this time range yet.</Empty>
            ) : table ? (
              <table>
                <thead>
                  <tr>
                    <th>Action</th>
                    <th className="num">Requests</th>
                    <th className="num">Share</th>
                  </tr>
                </thead>
                <tbody>
                  {shown.map((a) => (
                    <tr key={a}>
                      <td>
                        <ActionPill action={a} />
                      </td>
                      <td className="num">{count(d.by_action[a] ?? 0)}</td>
                      <td className="num">{percent(d.by_action[a] ?? 0, d.requests)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            ) : (
              <StackedBars points={d.series} window={d.window} step={d.step} shown={shown} />
            )}
          </div>

          <div className="grid-2">
            <div className="card">
              <h2>Rules that fired most</h2>
              {d.top_rules.length === 0 ? (
                <Empty>No rule matched in this time range.</Empty>
              ) : (
                <table>
                  <thead>
                    <tr>
                      <th>Rule</th>
                      <th>Action</th>
                      <th className="num">Requests</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.top_rules.map((r) => (
                      <tr key={r.rule}>
                        <td className="mono">{r.rule}</td>
                        <td>
                          <ActionPill action={r.action} />
                        </td>
                        <td className="num">{count(r.count)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>
            <div className="card">
              <h2>Where to look next</h2>
              <p className="muted" style={{ marginTop: 0 }}>
                The clients page lists the riskiest clients with the reasons behind each score. Open one to see its
                requests and how its score changed.
              </p>
              <Link to={`/t/${tenant}/clients`}>Go to clients</Link>
            </div>
          </div>

          {(d.monitored_rules ?? []).length > 0 && (
            <div className="card">
              <h2>Rules in monitor mode</h2>
              <p className="muted" style={{ marginTop: 0 }}>
                These rules only record what they match. Check that the clients they would have caught are bots before
                turning monitor off in the policy.
              </p>
              <table>
                <thead>
                  <tr>
                    <th>Rule</th>
                    <th className="num">Requests</th>
                    <th className="num">Clients</th>
                  </tr>
                </thead>
                <tbody>
                  {d.monitored_rules.map((m) => (
                    <tr key={m.rule}>
                      <td className="mono">{m.rule}</td>
                      <td className="num">{count(m.requests)}</td>
                      <td className="num">{count(m.clients)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
      )}
    </div>
  );
}
