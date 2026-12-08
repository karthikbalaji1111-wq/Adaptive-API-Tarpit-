import { diffLines, hunks } from "../lib/diff";

// Diff shows the lines that differ between two texts, with a little
// context, marked as added or removed by sign as well as by color.
export function Diff({ from, to, fromName, toName }: { from: string; to: string; fromName: string; toName: string }) {
  const lines = diffLines(from, to);
  if (!lines) return <div className="muted">These are too large to compare here.</div>;
  const hs = hunks(lines);
  if (hs.length === 0) return <div className="muted">No differences.</div>;
  const added = lines.filter((l) => l.kind === "add").length;
  const removed = lines.filter((l) => l.kind === "del").length;
  return (
    <div className="stack" style={{ gap: 6 }}>
      <div className="muted">
        From {fromName} to {toName}: {added} {added === 1 ? "line" : "lines"} added, {removed}{" "}
        {removed === 1 ? "line" : "lines"} removed.
      </div>
      <pre className="diff" aria-label={`Changes from ${fromName} to ${toName}`}>
        {hs.map((h, hi) => (
          <div key={hi} className="diff-hunk">
            {h.map((l, li) => (
              <div key={li} className={`diff-${l.kind}`}>
                {l.kind === "add" ? "+ " : l.kind === "del" ? "- " : "  "}
                {l.text}
              </div>
            ))}
          </div>
        ))}
      </pre>
    </div>
  );
}
