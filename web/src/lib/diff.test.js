import { describe, expect, it } from "vitest";
import { diffLines, hunks } from "./diff";
const kinds = (a, b) => diffLines(a, b)?.map((l) => `${l.kind[0]}${l.text}`);
describe("diffLines", () => {
    it("keeps equal text", () => {
        expect(kinds("a\nb", "a\nb")).toEqual(["sa", "sb"]);
    });
    it("marks one changed line", () => {
        expect(kinds("a\nb\nc", "a\nB\nc")).toEqual(["sa", "db", "aB", "sc"]);
    });
    it("handles additions and removals at the ends", () => {
        expect(kinds("b", "a\nb\nc")).toEqual(["aa", "sb", "ac"]);
        expect(kinds("a\nb\nc", "b")).toEqual(["da", "sb", "dc"]);
        expect(kinds("", "x")).toEqual(["d", "ax"]);
    });
    it("rebuilds both sides", () => {
        const a = "1\n2\n3\n4\n5\n6";
        const b = "1\n3\n4\nx\n5\n6\n7";
        const d = diffLines(a, b) ?? [];
        expect(d.filter((l) => l.kind !== "add").map((l) => l.text).join("\n")).toBe(a);
        expect(d.filter((l) => l.kind !== "del").map((l) => l.text).join("\n")).toBe(b);
    });
    it("refuses inputs too large to compare", () => {
        const big = Array.from({ length: 3000 }, (_, i) => String(i)).join("\n");
        expect(diffLines(big, `${big}\nx`)).toBeUndefined();
    });
});
describe("hunks", () => {
    it("keeps changes with a little context", () => {
        const a = Array.from({ length: 20 }, (_, i) => `line ${i}`).join("\n");
        const b = a.replace("line 3", "line three").replace("line 15", "line fifteen");
        const hs = hunks(diffLines(a, b) ?? [], 1);
        expect(hs).toHaveLength(2);
        expect(hs[0]?.map((l) => l.text)).toEqual(["line 2", "line 3", "line three", "line 4"]);
    });
    it("is empty when nothing changed", () => {
        expect(hunks(diffLines("a\nb", "a\nb") ?? [])).toEqual([]);
    });
});
