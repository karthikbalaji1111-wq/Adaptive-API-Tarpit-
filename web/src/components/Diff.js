import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { diffLines, hunks } from "../lib/diff";
// Diff shows the lines that differ between two texts, with a little
// context, marked as added or removed by sign as well as by color.
export function Diff({ from, to, fromName, toName }) {
    const lines = diffLines(from, to);
    if (!lines)
        return _jsx("div", { className: "muted", children: "These are too large to compare here." });
    const hs = hunks(lines);
    if (hs.length === 0)
        return _jsx("div", { className: "muted", children: "No differences." });
    const added = lines.filter((l) => l.kind === "add").length;
    const removed = lines.filter((l) => l.kind === "del").length;
    return (_jsxs("div", { className: "stack", style: { gap: 6 }, children: [_jsxs("div", { className: "muted", children: ["From ", fromName, " to ", toName, ": ", added, " ", added === 1 ? "line" : "lines", " added, ", removed, " ", removed === 1 ? "line" : "lines", " removed."] }), _jsx("pre", { className: "diff", "aria-label": `Changes from ${fromName} to ${toName}`, children: hs.map((h, hi) => (_jsx("div", { className: "diff-hunk", children: h.map((l, li) => (_jsxs("div", { className: `diff-${l.kind}`, children: [l.kind === "add" ? "+ " : l.kind === "del" ? "- " : "  ", l.text] }, li))) }, hi))) })] }));
}
