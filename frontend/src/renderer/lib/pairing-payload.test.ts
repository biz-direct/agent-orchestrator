// @vitest-environment node
import { describe, expect, it } from "vitest";
import { buildPairingOffer, PAIRING_LINK_BASE, pairingCodeUrl, parsePairingLink } from "./pairing-payload";

const base = {
	endpoints: [
		{ kind: "lan" as const, host: "192.168.1.42", port: 3011, secure: false },
		{ kind: "tunnel" as const, host: "abc.trycloudflare.com", port: 443, secure: true },
	],
	password: "pw-123",
	hostId: "h_x",
	name: "mbp",
	platform: "darwin",
};

function decodeFragment(url: string) {
	const code = url.slice(url.indexOf("#") + 1);
	const b64 = code.replace(/-/g, "+").replace(/_/g, "/");
	const pad = b64.length % 4 === 0 ? "" : "=".repeat(4 - (b64.length % 4));
	return JSON.parse(atob(b64 + pad));
}

describe("buildPairingOffer", () => {
	// Every reachable address goes into the code, because the phone races them.
	// A code naming a single address goes stale as soon as the machine moves.
	it("carries every advertised endpoint", () => {
		const offer = buildPairingOffer(base);

		expect(offer.v).toBe(2);
		expect(offer.endpoints).toHaveLength(2);
		expect(offer.hostId).toBe("h_x");
		expect(offer.token).toBe("pw-123");
	});

	it("refuses to build an offer with nothing to connect to", () => {
		expect(() => buildPairingOffer({ ...base, endpoints: [] })).toThrow();
	});
});

describe("pairingCodeUrl", () => {
	// The payload rides in the fragment so it is never sent to a server: a
	// scanned https link must not put the connection token into web logs or a
	// referrer header.
	it("puts the payload in the fragment, not the query", () => {
		const url = pairingCodeUrl(buildPairingOffer(base), "https://aoagents.dev/pair");

		expect(url.split("#")[0]).toBe("https://aoagents.dev/pair");
		expect(url.split("#")[0]).not.toContain("pw-123");
	});

	it("survives a round trip back to the original offer", () => {
		const offer = buildPairingOffer(base);
		expect(decodeFragment(pairingCodeUrl(offer, "aomobile://pair"))).toEqual(offer);
	});

	// Padding is stripped to keep the QR small; the phone restores it.
	it("emits unpadded base64url so the QR stays small", () => {
		const code = pairingCodeUrl(buildPairingOffer(base), "aomobile://pair").split("#")[1];

		expect(code).not.toContain("=");
		expect(code).not.toContain("+");
		expect(code).not.toContain("/");
	});
});

describe("parsePairingLink", () => {
	const link = (offer: object) => `${PAIRING_LINK_BASE}#${btoa(JSON.stringify(offer)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "")}`;

	it("reads a computer's link, a name outside ASCII included, and orders its addresses as the phone tries them", () => {
		const offer = buildPairingOffer({
			...base,
			name: "Dhruv’s Mac mini",
			endpoints: [
				{ kind: "tunnel", host: "abc.trycloudflare.com", port: 443, secure: true },
				{ kind: "relay", host: "relay.example", port: 443, secure: true },
				{ kind: "tailscale", host: "mini.tail1234.ts.net", port: 443, secure: true },
				{ kind: "lan", host: "192.168.1.42", port: 3011, secure: false },
				{ kind: "lan", host: "fe80::1", port: 3011, secure: false },
			],
		});
		const parsed = parsePairingLink(`  ${pairingCodeUrl(offer, PAIRING_LINK_BASE)}\n`);
		expect(parsed).toMatchObject({ ok: true, offer: { hostId: "h_x", name: "Dhruv’s Mac mini", token: "pw-123" } });
		expect(parsed.ok && parsed.addresses).toEqual([
			"http://192.168.1.42:3011",
			"http://[fe80::1]:3011",
			"https://mini.tail1234.ts.net",
			"https://abc.trycloudflare.com",
		]);
	});

	it.each([
		["text that is not a link", "hello there", "malformed"],
		["another app's link", "https://example.com/pair#abc", "malformed"],
		["a link cut short", `${PAIRING_LINK_BASE}#eyJ2Ijoy`, "malformed"],
		["a link with no code", link({ v: 2, hostId: "h_x", endpoints: base.endpoints }), "malformed"],
		["a link with no host identity", link({ v: 2, token: "pw", endpoints: base.endpoints }), "malformed"],
		["a newer version", link({ v: 3, hostId: "h_x", token: "pw", endpoints: base.endpoints }), "unsupported"],
		["a v1 code", JSON.stringify({ v: 1, host: "192.168.1.42", port: 3011, password: "pw" }), "unsupported"],
		["only a relay", link({ v: 2, hostId: "h_x", token: "pw", endpoints: [{ kind: "relay", host: "r.example", port: 443, secure: true }] }), "no-address"],
		["an address that would change the URL", link({ v: 2, hostId: "h_x", token: "pw", endpoints: [{ kind: "lan", host: "evil.example/x@192.168.1.2", port: 3011, secure: false }] }), "no-address"],
	])("refuses %s", (_name, text, reason) => {
		expect(parsePairingLink(text)).toEqual({ ok: false, reason });
	});
});
