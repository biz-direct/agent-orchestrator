// Weak imports in the native files we compile for macOS (#272).
//
// A function the selected SDK marks as newer than the deployment target is
// linked weakly: it is null at run time on older macOS, and C code that calls
// it without a runtime check crashes there. Which SDK is selected depends on
// the build machine, so both checks here read only the binary or the SDK and
// give the same answer whoever builds.
import { spawnSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

// Weak imports that are safe on every macOS we support. Swift runtime
// symbols are guarded by the Swift compiler itself. The libSystem ones come
// from Swift's back-deployment support and exist since macOS 10.12 or older.
// Add a symbol here only after checking it exists on the minimum macOS.
const ALLOWED_LIBSYSTEM = new Set(["_os_release", "_os_unfair_lock_lock", "_os_unfair_lock_trylock", "_os_unfair_lock_unlock", "_voucher_adopt"]);

/** The undefined weak symbols in `nm -m` output, with the library each comes from. */
export function parseWeakImports(nmOutput) {
	const imports = [];
	for (const line of nmOutput.split("\n")) {
		const match = /\(undefined\) weak external (\S+)(?: \(from ([^)]+)\))?/.exec(line);
		if (match) imports.push({ symbol: match[1], library: match[2] ?? "" });
	}
	return imports;
}

/** The weak imports that may be missing on the minimum macOS. */
export function unsafeWeakImports(imports) {
	return imports.filter(({ symbol, library }) => {
		if (library.startsWith("libswift") || symbol.startsWith("__swift_FORCE_LOAD_$_")) return false;
		return !(library === "libSystem" && ALLOWED_LIBSYSTEM.has(symbol));
	});
}

/** Fails when any file has a weak import that may be missing on the minimum macOS. */
export function assertNoUnsafeWeakImports(files, readNm = nmOf) {
	const problems = [];
	for (const file of files) {
		const unsafe = unsafeWeakImports(parseWeakImports(readNm(file)));
		const names = [...new Set(unsafe.map(({ symbol, library }) => (library ? `${symbol} (from ${library})` : symbol)))];
		if (names.length > 0) problems.push(`${file}: ${names.join(", ")}`);
	}
	if (problems.length > 0) {
		throw new Error(
			"Native files weakly import functions that may be missing on the oldest supported macOS, " +
				"so they can crash there. Build without them (see frontend/scripts/build-tmux.mjs) " +
				`or, after checking the minimum macOS has them, allow them in frontend/scripts/mac-weak-imports.mjs:\n${problems.join("\n")}`,
		);
	}
}

function nmOf(file) {
	const result = spawnSync("nm", ["-m", file], { encoding: "utf8", maxBuffer: 256 * 1024 * 1024 });
	if (result.error) throw result.error;
	if (result.status !== 0) throw new Error(`nm -m ${file} failed: ${result.stderr}`);
	return result.stdout;
}

/**
 * The native files of a packaged app's Resources that this repository
 * compiles: the bundled tmux, the daemon, the Swift helpers and every Node
 * addon. Downloaded runtimes (Node, cloudflared, agent-browser) are built by
 * their projects for their own minimum and are not listed.
 */
export function packagedNativeFiles(resourcesPath) {
	const files = [
		join(resourcesPath, "tmux", "bin", "tmux"),
		join(resourcesPath, "update-helper", "ao-update-progress"),
		join(resourcesPath, "wake-helper", "ao-wake"),
		join(resourcesPath, "dictation-helper", "Orchestrator.app", "Contents", "MacOS", "Orchestrator"),
	];
	const daemon = join(resourcesPath, "daemon");
	if (existsSync(daemon)) {
		for (const entry of readdirSync(daemon)) {
			const file = join(daemon, entry);
			if (statSync(file).isFile() && isMachO(file)) files.push(file);
		}
	}
	files.push(...nodeAddons(join(resourcesPath, "app.asar.unpacked")));
	return files.filter((file) => existsSync(file));
}

function nodeAddons(dir) {
	if (!existsSync(dir)) return [];
	const found = [];
	for (const entry of readdirSync(dir, { withFileTypes: true })) {
		const path = join(dir, entry.name);
		if (entry.isDirectory()) found.push(...nodeAddons(path));
		else if (entry.isFile() && entry.name.endsWith(".node")) found.push(path);
	}
	return found;
}

function isMachO(file) {
	const magic = readFileSync(file).subarray(0, 4).toString("hex");
	return ["cffaedfe", "cefaedfe", "cafebabe", "bebafeca"].includes(magic);
}

/** Compares dotted versions such as "11.0" and "27.0.1". */
function newerThan(version, target) {
	const a = version.split(".").map(Number);
	const b = target.split(".").map(Number);
	for (let i = 0; i < Math.max(a.length, b.length); i += 1) {
		const diff = (a[i] ?? 0) - (b[i] ?? 0);
		if (diff !== 0) return diff > 0;
	}
	return false;
}

const AVAILABILITY = [
	/\b(?:__)?API_AVAILABLE(?:_BEGIN)?\([^;]*?\bmacosx?\((\d+(?:\.\d+)*)\)/,
	/\b__OSX_AVAILABLE_STARTING\(\s*__MAC_(\d+(?:_\d+)*)/,
	/\b__OSX_AVAILABLE_BUT_DEPRECATED\(\s*__MAC_(\d+(?:_\d+)*)/,
	/\b__OSX_AVAILABLE\((\d+(?:\.\d+)*)\)/,
];

const LEADING_AVAILABILITY = /^(?:(?:__)?(?:API|OSX)_AVAILABLE\w*\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\)\s*)+/;

function availableFrom(line) {
	for (const pattern of AVAILABILITY) {
		const match = pattern.exec(line);
		if (match) return match[1].replaceAll("_", ".");
	}
	return null;
}

/**
 * The functions a header declares as available only after the target macOS.
 * A declaration counts when its availability is on the same line or on the
 * line just before it; anything else is left to the weak-import check.
 */
export function functionsNewerThan(headerText, target) {
	const names = new Set();
	let pending = null;
	for (const raw of headerText.split("\n")) {
		const line = raw.trim();
		const version = availableFrom(line);
		const rest = line.replace(LEADING_AVAILABILITY, "");
		if (version !== null && rest === "") {
			pending = version;
			continue;
		}
		const name = /^(?:extern\s+)?[A-Za-z_][\w\s*]*?\b([A-Za-z_]\w*)\s*\(/.exec(rest)?.[1];
		const from = version ?? pending;
		pending = null;
		if (name && !name.startsWith("_") && from && newerThan(from, target)) names.add(name);
	}
	return names;
}

/** The functions in the SDK's C headers that are newer than the target macOS. */
export function sdkFunctionsNewerThan(sdkPath, target) {
	const names = new Set();
	const walk = (dir) => {
		for (const entry of readdirSync(dir, { withFileTypes: true })) {
			const path = join(dir, entry.name);
			if (entry.isDirectory()) walk(path);
			else if (entry.isFile() && entry.name.endsWith(".h")) {
				for (const name of functionsNewerThan(readFileSync(path, "utf8"), target)) names.add(name);
			}
		}
	};
	walk(join(sdkPath, "usr", "include"));
	return names;
}

/**
 * Autoconf cache presets that make configure treat each newer function it
 * mentions as missing, so the build never uses it. Configure scripts often
 * check functions in a loop, so a plain mention of the name counts.
 */
export function configurePresets(newer, configureScripts) {
	const presets = {};
	for (const name of [...newer].sort()) {
		const word = new RegExp(`(?<![A-Za-z0-9])${name}(?![A-Za-z0-9_])`);
		if (configureScripts.some((text) => word.test(text))) presets[`ac_cv_func_${name}`] = "no";
	}
	return presets;
}
