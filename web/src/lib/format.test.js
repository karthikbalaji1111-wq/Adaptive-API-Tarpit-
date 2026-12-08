import { describe, expect, it } from "vitest";
import { addresses, ago, bytes, canaryIn, count, ms, niceMax, percent } from "./format";
describe("format", () => {
    it("names a chain's addresses briefly", () => {
        expect(addresses([])).toBe("no address recorded");
        expect(addresses(["", ""])).toBe("no address recorded");
        expect(addresses(["1.1.1.1", "1.1.1.1", "2.2.2.2"])).toBe("1.1.1.1, 2.2.2.2");
        expect(addresses(["a", "b", "c", "d", "e", "f"], 4)).toBe("a, b, c, d and 2 more");
    });
    it("finds a canary id in a path", () => {
        expect(canaryIn("/api/products/734218650")).toBe("734218650");
        expect(canaryIn("/api/products/734218650/reviews?page=2")).toBe("734218650");
        expect(canaryIn("/u/3f2b9c1e-7d4a-4b2c-a1d3-9e8f7a6b5c4d")).toBe("3f2b9c1e-7d4a-4b2c-a1d3-9e8f7a6b5c4d");
        expect(canaryIn("/items/deadbeef01")).toBe("deadbeef01");
        expect(canaryIn("/api/products/7")).toBe("");
        expect(canaryIn("/api/products/DEADBEEF01")).toBe("");
        expect(canaryIn("/api/products?id=734218650")).toBe("");
    });
    it("counts", () => {
        expect(count(950)).toBe("950");
        expect(count(9_999)).toBe("9,999");
        expect(count(12_345)).toBe("12.3K");
    });
    it("percents", () => {
        expect(percent(1, 0)).toBe("0%");
        expect(percent(1, 200)).toBe("0.5%");
        expect(percent(50, 200)).toBe("25%");
    });
    it("durations and sizes", () => {
        expect(ms(2.25)).toBe("2.3 ms");
        expect(ms(120)).toBe("120 ms");
        expect(ms(1500)).toBe("1.5 s");
        expect(bytes(512)).toBe("512 B");
        expect(bytes(2048)).toBe("2.0 KB");
    });
    it("ago", () => {
        const now = Date.parse("2026-01-01T12:00:00Z");
        expect(ago("2026-01-01T11:59:30Z", now)).toBe("30s ago");
        expect(ago("2026-01-01T09:00:00Z", now)).toBe("3h ago");
        expect(ago(null, now)).toBe("never");
    });
    it("nice axis maximum", () => {
        expect(niceMax(0)).toBe(1);
        expect(niceMax(7)).toBe(10);
        expect(niceMax(130)).toBe(200);
        expect(niceMax(4100)).toBe(5000);
    });
});
