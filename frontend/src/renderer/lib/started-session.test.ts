import { describe, expect, it } from "vitest";
import { startedSession } from "./started-session";

describe("startedSession", () => {
	it("returns the session a spawn started, and none for a queued start", () => {
		expect(startedSession({ session: { id: "s1" } })).toEqual({ id: "s1" });
		expect(startedSession<{ session: { id: string } } | { queuedStart: { id: string } }>({ queuedStart: { id: "q1" } })).toBeUndefined();
		expect(startedSession(undefined)).toBeUndefined();
	});
});
