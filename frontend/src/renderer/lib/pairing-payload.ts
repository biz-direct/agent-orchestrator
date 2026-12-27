/**
 * Building the pairing code the mobile app scans.
 *
 * Pure, and deliberately not inside the modal: it is the wire contract with the
 * phone, and the phone's parser is tested against the same shape in
 * packages/mobile/lib/pairingCode.ts.
 */

export type PairingEndpointKind = "lan" | "tailscale" | "tunnel" | "relay";

export type PairingEndpoint = {
	/**
	 * Typed as a plain string, not the union above, to match what the daemon's
	 * generated schema produces. The desktop only passes the value through into
	 * the pairing code — the phone is what validates it — so narrowing here
	 * would reject a newer daemon advertising a kind this build predates.
	 */
	kind: string;
	host: string;
	port: number;
	secure: boolean;
};

export type PairingOffer = {
	v: 2;
	hostId: string;
	name: string;
	platform: string;
	endpoints: PairingEndpoint[];
	token: string;
};

export type PairingOfferInput = {
	endpoints: readonly PairingEndpoint[];
	password: string;
	hostId: string;
	name: string;
	platform: string;
};

/**
 * Assembles the offer for a QR or a copyable code.
 *
 * Carries every endpoint the daemon advertises rather than one chosen address:
 * the phone races them, so a machine on both Wi-Fi and Ethernet offers both,
 * and a tunnel entry keeps it reachable from any network.
 *
 * Throws on an empty endpoint list. A code with nothing to connect to is worse
 * than no code — it looks scannable and cannot work — so the caller must show
 * "preparing" instead.
 */
export function buildPairingOffer(input: PairingOfferInput): PairingOffer {
	if (input.endpoints.length === 0) {
		throw new Error("cannot build a pairing offer with no endpoints");
	}
	return {
		v: 2,
		hostId: input.hostId,
		name: input.name,
		platform: input.platform,
		endpoints: [...input.endpoints],
		token: input.password,
	};
}

/** base64url, unpadded: shorter QR, and safe inside a URL fragment. Non-ASCII
 * is escaped in the JSON, so a name like "Dhruv’s Mac mini" encodes and every
 * parser reads it back unchanged. */
function toBase64Url(json: string): string {
	const ascii = json.replace(/[\u0080-\uffff]/g, (char) => `\\u${char.charCodeAt(0).toString(16).padStart(4, "0")}`);
	return btoa(ascii).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/**
 * Wraps an offer in a scannable link.
 *
 * The payload goes in the fragment, never the query. Fragments are not sent to
 * servers, so even when the https form is opened by a browser the connection
 * token stays out of web logs and referrer headers.
 */
export function pairingCodeUrl(offer: PairingOffer, base: string): string {
	return `${base}#${toBase64Url(JSON.stringify(offer))}`;
}

/** The scheme the phone app registers. The desktop registers no handler for it:
 * a computer accepts the same link only when it is pasted. */
export const PAIRING_LINK_BASE = "aomobile://pair";

export function endpointUrl({ host, port, secure }: PairingEndpoint): string {
	const name = host.includes(":") ? `[${host}]` : host;
	const defaultPort = secure ? 443 : 80;
	return `${secure ? "https" : "http"}://${name}${port && port !== defaultPort ? `:${port}` : ""}`;
}

/** The order the phone tries endpoints in. A relay needs Orchestrator Cloud, so a computer never uses one. */
const COMPUTER_ENDPOINT_ORDER = ["lan", "tailscale", "tunnel"];

export type PairingLinkResult =
	| { ok: true; offer: PairingOffer; addresses: string[] }
	| { ok: false; reason: "malformed" | "unsupported" | "no-address" };

function usableEndpoint(value: unknown): value is PairingEndpoint {
	if (typeof value !== "object" || value === null) return false;
	const e = value as Record<string, unknown>;
	return (
		typeof e.kind === "string" &&
		COMPUTER_ENDPOINT_ORDER.includes(e.kind) &&
		typeof e.host === "string" &&
		/^[A-Za-z0-9.:%-]+$/.test(e.host) &&
		typeof e.port === "number" &&
		Number.isInteger(e.port) &&
		e.port > 0 &&
		e.port < 65536 &&
		typeof e.secure === "boolean"
	);
}

/** Reads a pasted pairing link, and lists its addresses in the order to try them. */
export function parsePairingLink(text: string): PairingLinkResult {
	const trimmed = text.trim();
	const payload = trimmed.toLowerCase().startsWith(`${PAIRING_LINK_BASE}#`) ? trimmed.slice(PAIRING_LINK_BASE.length + 1) : trimmed;
	let parsed: unknown;
	try {
		parsed = JSON.parse(/^[A-Za-z0-9_-]+$/.test(payload) ? atob(payload.replace(/-/g, "+").replace(/_/g, "/").padEnd(Math.ceil(payload.length / 4) * 4, "=")) : payload);
	} catch {
		return { ok: false, reason: "malformed" };
	}
	if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return { ok: false, reason: "malformed" };
	const o = parsed as Record<string, unknown>;
	if (typeof o.v === "number" && o.v !== 2) return { ok: false, reason: "unsupported" };
	if (o.v !== 2 || typeof o.hostId !== "string" || !o.hostId || typeof o.token !== "string" || !o.token || !Array.isArray(o.endpoints)) {
		return { ok: false, reason: "malformed" };
	}
	const endpoints = o.endpoints.filter(usableEndpoint);
	if (endpoints.length === 0) return { ok: false, reason: "no-address" };
	const ordered = COMPUTER_ENDPOINT_ORDER.flatMap((kind) => endpoints.filter((endpoint) => endpoint.kind === kind));
	return {
		ok: true,
		offer: {
			v: 2,
			hostId: o.hostId,
			name: typeof o.name === "string" ? o.name : "",
			platform: typeof o.platform === "string" ? o.platform : "",
			endpoints,
			token: o.token,
		},
		addresses: [...new Set(ordered.map(endpointUrl))],
	};
}
