export type RemoteAddressRisk = { plainPublic: boolean; publicTunnel: boolean };

const TUNNEL_SUFFIXES = [".trycloudflare.com"];
const LOCAL_NAME_SUFFIXES = [".localhost", ".local", ".lan", ".home.arpa", ".internal", ".ts.net"];

function ipv4Octets(host: string): number[] | null {
	const parts = host.split(".");
	if (parts.length !== 4 || parts.some((part) => !/^\d{1,3}$/.test(part))) return null;
	const octets = parts.map(Number);
	return octets.every((octet) => octet <= 255) ? octets : null;
}

function isLocalIPv4([a, b]: number[]): boolean {
	return a === 127 || a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 169 && b === 254) || (a === 100 && b >= 64 && b <= 127);
}

function isLocalIPv6(host: string): boolean {
	if (host === "::1") return true;
	const mapped = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(host);
	if (mapped) {
		const high = parseInt(mapped[1], 16);
		const low = parseInt(mapped[2], 16);
		return isLocalIPv4([high >> 8, high & 255, low >> 8, low & 255]);
	}
	const first = parseInt(host.split(":")[0] || "0", 16);
	return (first & 0xfe00) === 0xfc00 || (first & 0xffc0) === 0xfe80;
}

function isLocalHost(host: string): boolean {
	if (host.includes(":")) return isLocalIPv6(host);
	const octets = ipv4Octets(host);
	if (octets) return isLocalIPv4(octets);
	return host === "localhost" || !host.includes(".") || LOCAL_NAME_SUFFIXES.some((suffix) => host.endsWith(suffix));
}

export function remoteAddressRisk(address: string): RemoteAddressRisk {
	const typed = address.trim();
	let url: URL;
	try {
		url = new URL(typed.includes("://") ? typed : `http://${typed}`);
	} catch {
		return { plainPublic: false, publicTunnel: false };
	}
	const host = url.hostname.toLowerCase().replace(/^\[|\]$/g, "").replace(/\.$/, "");
	return {
		plainPublic: url.protocol === "http:" && host !== "" && !isLocalHost(host),
		publicTunnel: TUNNEL_SUFFIXES.some((suffix) => host.endsWith(suffix)),
	};
}
