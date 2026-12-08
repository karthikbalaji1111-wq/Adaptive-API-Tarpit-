import { describe, expect, it } from "vitest";
import { bucketize, parseGoDuration } from "./charts";
describe("charts", () => {
    it("parses Go durations", () => {
        expect(parseGoDuration("1h0m0s")).toBe(3_600_000);
        expect(parseGoDuration("15m0s")).toBe(900_000);
        expect(parseGoDuration("10s")).toBe(10_000);
        expect(parseGoDuration("168h0m0s")).toBe(604_800_000);
    });
    it("fills every step of the window and drops hidden actions", () => {
        const now = Date.parse("2026-01-01T12:00:30Z");
        const points = [
            { time: "2026-01-01T12:00:00Z", action: "allow", count: 5 },
            { time: "2026-01-01T12:00:00Z", action: "deceive", count: 2 },
            { time: "2026-01-01T11:58:00Z", action: "allow", count: 1 },
        ];
        const b = bucketize(points, 5 * 60_000, 60_000, now, ["deceive", "allow"]);
        expect(b).toHaveLength(5);
        expect(b[4].total).toBe(7);
        expect(b[2].counts.allow).toBe(1);
        expect(b[0].total).toBe(0);
        const stopped = bucketize(points, 5 * 60_000, 60_000, now, ["deceive"]);
        expect(stopped[4].total).toBe(2);
    });
});
