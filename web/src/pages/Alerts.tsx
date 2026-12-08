import { useState, type FormEvent } from "react";
import { useParams } from "react-router";

import { Empty, ErrorBanner, Loading, PageHead } from "../components/ui";
import { api, type AlertEvent, type AlertFormat, type PingResult, type Webhook } from "../lib/api";
import { ago, dateTime, ms } from "../lib/format";
import { useAction, useLoad } from "../lib/hooks";

const EVENTS: { id: AlertEvent; label: string; help: string }[] = [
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
  const [events, setEvents] = useState<AlertEvent[]>(EVENTS.map((e) => e.id));
  const [minScore, setMinScore] = useState(80);
  const [format, setFormat] = useState<AlertFormat>("json");
  const [secret, setSecret] = useState<NewSecret>();
  const [open, setOpen] = useState<string>();

  const create = useAction(async () => {
    const r = await api.createWebhook(tenant, { url, events, min_score: minScore, format });
    setSecret({ value: r.secret });
    setUrl("");
    hooks.reload();
  });

  const toggle = (id: AlertEvent) => setEvents((cur) => (cur.includes(id) ? cur.filter((e) => e !== id) : [...cur, id]));

  return (
    <div className="stack">
      <PageHead
        title="Alerts"
        sub="Webhooks hear about new bots within a minute. Each delivery is signed, so your receiver can check it came from here."
      />
      <ErrorBanner error={hooks.error ?? create.error} />
      {secret && <SecretBanner secret={secret} onDone={() => setSecret(undefined)} />}
      <form
        className="card row"
        onSubmit={(e: FormEvent) => {
          e.preventDefault();
          void create.run();
        }}
      >
        <label className="field" style={{ flex: 2 }}>
          Receiver URL
          <input type="url" required value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://hooks.example.com/tarpit" />
        </label>
        <fieldset className="field">
          <legend>Send</legend>
          {EVENTS.map((e) => (
            <label key={e.id} title={`Sent when ${e.help}`} className="row" style={{ gap: 6 }}>
              <input type="checkbox" checked={events.includes(e.id)} onChange={() => toggle(e.id)} />
              {e.label}
            </label>
          ))}
        </fieldset>
        <label className="field">
          Risk threshold
          <input type="number" min={0} max={100} value={minScore} onChange={(e) => setMinScore(Number(e.target.value))} />
        </label>
        <label className="field">
          Body
          <select value={format} onChange={(e) => setFormat(e.target.value as AlertFormat)}>
            <option value="json">Signed JSON</option>
            <option value="slack">Slack message</option>
          </select>
        </label>
        <button className="primary" type="submit" disabled={create.busy || events.length === 0} style={{ alignSelf: "flex-end" }}>
          Add webhook
        </button>
      </form>
      <div className="card">
        {!hooks.data && hooks.loading ? (
          <Loading />
        ) : hooks.data?.length === 0 ? (
          <Empty>No webhooks yet. Add one above to hear about bots as they are found.</Empty>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Receiver</th>
                <th>Sends</th>
                <th className="num">Threshold</th>
                <th>Created</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {hooks.data?.map((h) => (
                <WebhookRow
                  key={h.id}
                  tenant={tenant}
                  hook={h}
                  open={open === h.id}
                  onToggle={() => setOpen(open === h.id ? undefined : h.id)}
                  onChanged={hooks.reload}
                  onSecret={setSecret}
                />
              ))}
            </tbody>
          </table>
        )}
      </div>
      <p className="muted">
        Each delivery is a JSON POST with the event type in the Tarpit-Event header and a signature in Tarpit-Signature,
        made of the send time and an HMAC-SHA256 of the time and body. Slack messages carry the same signature, with one line
        of text as the body. The same bot is reported to a webhook at most once per quiet period, six hours by default.
        A failed delivery is tried again on the next round.
      </p>
    </div>
  );
}

// NewSecret is a secret just made, and, after a rotation, until when the
// replaced one keeps signing beside it.
interface NewSecret {
  value: string;
  oldUntil?: string;
}

function SecretBanner({ secret, onDone }: { secret: NewSecret; onDone: () => void }) {
  return (
    <div className="banner">
      <strong>Copy this signing secret now. It will not be shown again.</strong>
      <div className="secret" style={{ marginTop: 6 }}>
        {secret.value}
      </div>
      {secret.oldUntil && (
        <div style={{ marginTop: 6 }}>
          Deliveries carry a signature from the old secret too until {dateTime(secret.oldUntil)}, so update your receiver
          before then.
        </div>
      )}
      <div className="row" style={{ marginTop: 6 }}>
        <button type="button" onClick={() => void navigator.clipboard.writeText(secret.value)}>
          Copy
        </button>
        <button type="button" onClick={onDone}>
          Done
        </button>
      </div>
    </div>
  );
}

// LastDeliveryLine says in a few words how the latest delivery went, so
// a receiver that started failing stands out without opening the row.
function LastDeliveryLine({ last }: { last: Webhook["last_delivery"] }) {
  if (!last) return <div className="muted">Nothing sent yet</div>;
  const when = <span title={dateTime(last.at)}>{ago(last.at)}</span>;
  if (last.ok) return <div className="muted">Last delivered {when}</div>;
  const why = last.error || (last.status ? `answered ${last.status}` : "failed");
  return (
    <div style={{ color: "var(--critical)" }}>
      Last delivery failed {when}: {why}
    </div>
  );
}

function WebhookRow({
  tenant,
  hook,
  open,
  onToggle,
  onChanged,
  onSecret,
}: {
  tenant: string;
  hook: Webhook;
  open: boolean;
  onToggle: () => void;
  onChanged: () => void;
  onSecret: (s: NewSecret) => void;
}) {
  const [ping, setPing] = useState<PingResult>();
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

  return (
    <>
      <tr style={{ opacity: hook.disabled ? 0.55 : 1 }}>
        <td>
          <button type="button" className="link mono" onClick={onToggle} aria-expanded={open}>
            {hook.url}
          </button>
          {hook.disabled && <span className="muted"> (paused)</span>}
          {hook.old_secret_until && (
            <div className="muted">Old secret also signs until {dateTime(hook.old_secret_until)}</div>
          )}
          <LastDeliveryLine last={hook.last_delivery} />
        </td>
        <td>
          {hook.events.map((e) => EVENTS.find((x) => x.id === e)?.label ?? e).join(", ")}
          {hook.format === "slack" && <span className="muted"> as Slack messages</span>}
        </td>
        <td className="num">{hook.min_score}</td>
        <td title={dateTime(hook.created_at)}>
          {ago(hook.created_at)} <span className="muted">by {hook.created_by}</span>
        </td>
        <td className="num">
          <div className="row" style={{ justifyContent: "flex-end", gap: 6 }}>
            <button type="button" disabled={test.busy} onClick={() => void test.run()}>
              {test.busy ? "Sending…" : "Send test"}
            </button>
            <button type="button" disabled={flip.busy} onClick={() => void flip.run()}>
              {hook.disabled ? "Resume" : "Pause"}
            </button>
            <button
              type="button"
              disabled={rotate.busy}
              onClick={() => window.confirm("Make a new secret? The old one keeps signing beside it for a day.") && void rotate.run()}
            >
              New secret
            </button>
            <button
              type="button"
              className="danger"
              disabled={remove.busy}
              onClick={() => window.confirm(`Delete the webhook for ${hook.url}?`) && void remove.run()}
            >
              Delete
            </button>
          </div>
        </td>
      </tr>
      {(error || ping) && (
        <tr>
          <td colSpan={5}>
            <ErrorBanner error={error} />
            {ping && (
              <span className={ping.ok ? "" : "muted"}>
                Test {ping.ok ? "delivered" : "failed"}
                {ping.status > 0 && `, receiver answered ${ping.status}`}
                {ping.error && `: ${ping.error}`} ({ms(ping.duration_ms)})
              </span>
            )}
          </td>
        </tr>
      )}
      {open && (
        <tr>
          <td colSpan={5}>
            <Deliveries tenant={tenant} hook={hook.id} />
          </td>
        </tr>
      )}
    </>
  );
}

function Deliveries({ tenant, hook }: { tenant: string; hook: string }) {
  const ds = useLoad(`deliveries:${tenant}:${hook}`, () => api.deliveries(tenant, hook), 15_000);
  if (ds.error) return <ErrorBanner error={ds.error} />;
  if (!ds.data) return <Loading />;
  if (ds.data.length === 0) return <Empty>Nothing sent yet.</Empty>;
  return (
    <table>
      <thead>
        <tr>
          <th>Sent</th>
          <th>Event</th>
          <th className="num">Answer</th>
          <th className="num">Tries</th>
          <th className="num">Took</th>
          <th>Error</th>
        </tr>
      </thead>
      <tbody>
        {ds.data.map((d) => (
          <tr key={d.id}>
            <td title={dateTime(d.at)}>{ago(d.at)}</td>
            <td className="mono">{d.event_type}</td>
            <td className="num">{d.status || "none"}</td>
            <td className="num">{d.attempts}</td>
            <td className="num">{ms(d.duration_ms)}</td>
            <td className="muted">{d.error}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
