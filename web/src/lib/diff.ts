// A line diff for reviewing policy changes. Policies are a few hundred
// lines at most, so the plain longest common subsequence table is fast
// enough and keeps this free of dependencies.

export interface DiffLine {
  kind: "same" | "add" | "del";
  text: string;
}

// maxCells caps the table, so a huge paste cannot freeze the page.
const maxCells = 4_000_000;

// diffLines returns the lines of a and b in order, each marked as kept,
// added in b or removed from a. It returns undefined when the inputs are
// too large to compare.
export function diffLines(a: string, b: string): DiffLine[] | undefined {
  const x = a.split("\n");
  const y = b.split("\n");
  const n = x.length;
  const m = y.length;
  if ((n + 1) * (m + 1) > maxCells) return undefined;

  // len(i, j) is the longest common run of x[i:] and y[j:].
  const lcs = new Uint32Array((n + 1) * (m + 1));
  const len = (i: number, j: number) => lcs[i * (m + 1) + j] ?? 0;
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i * (m + 1) + j] = x[i] === y[j] ? len(i + 1, j + 1) + 1 : Math.max(len(i + 1, j), len(i, j + 1));
    }
  }

  const out: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < n || j < m) {
    const xi = x[i];
    const yj = y[j];
    if (xi !== undefined && xi === yj) {
      out.push({ kind: "same", text: xi });
      i++;
      j++;
    } else if (xi !== undefined && (yj === undefined || len(i + 1, j) >= len(i, j + 1))) {
      out.push({ kind: "del", text: xi });
      i++;
    } else if (yj !== undefined) {
      out.push({ kind: "add", text: yj });
      j++;
    }
  }
  return out;
}

// Hunk is a run of changes with a little unchanged context around it.
export type Hunk = DiffLine[];

// hunks keeps only the changed lines and context lines around each change,
// so a one line edit in a long policy shows as a few lines.
export function hunks(lines: DiffLine[], context = 2): Hunk[] {
  const keep = new Array<boolean>(lines.length).fill(false);
  lines.forEach((l, i) => {
    if (l.kind === "same") return;
    for (let k = Math.max(0, i - context); k <= Math.min(lines.length - 1, i + context); k++) keep[k] = true;
  });
  const out: Hunk[] = [];
  let cur: Hunk = [];
  lines.forEach((l, i) => {
    if (keep[i]) {
      cur.push(l);
    } else if (cur.length > 0) {
      out.push(cur);
      cur = [];
    }
  });
  if (cur.length > 0) out.push(cur);
  return out;
}
