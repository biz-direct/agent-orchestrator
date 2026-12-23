import { describe, expect, it } from "vitest";
import {
	assertNoUnsafeWeakImports,
	configurePresets,
	functionsNewerThan,
	parseWeakImports,
	unsafeWeakImports,
} from "./mac-weak-imports.mjs";

const swiftHelper = `
                 (undefined) external _free (from libSystem)
                 (undefined) weak external __swift_FORCE_LOAD_$_swiftFoundation (from libswiftFoundation)
                 (undefined) weak external _os_unfair_lock_lock (from libSystem)
                 (undefined) weak external _voucher_adopt (from libSystem)
                 (undefined) weak external _swift_coroFrameAlloc (from libswiftCore)
0000000100008000 (__DATA,__data) weak external __ZNSt3__119piecewise_constructE
`;
const tmuxOnNewSdk = `
                 (undefined) external _pipe (from libSystem)
                 (undefined) weak external _pipe2 (from libSystem)
`;

describe("weak imports", () => {
	it("reads only undefined weak symbols", () => {
		expect(parseWeakImports(tmuxOnNewSdk)).toEqual([{ symbol: "_pipe2", library: "libSystem" }]);
		expect(parseWeakImports(swiftHelper).map(({ symbol }) => symbol)).not.toContain("__ZNSt3__119piecewise_constructE");
	});

	it("allows Swift runtime imports and old libSystem functions, nothing else", () => {
		expect(unsafeWeakImports(parseWeakImports(swiftHelper))).toEqual([]);
		expect(unsafeWeakImports([{ symbol: "_dup3", library: "libSystem" }, { symbol: "_newApi", library: "Foundation" }])).toHaveLength(2);
	});

	it("fails the build with every file and symbol named, whatever machine runs it", () => {
		const nm = { "/app/tmux": tmuxOnNewSdk, "/app/ao-wake": swiftHelper };
		expect(() => assertNoUnsafeWeakImports(["/app/ao-wake"], (file) => nm[file])).not.toThrow();
		expect(() => assertNoUnsafeWeakImports(["/app/tmux", "/app/ao-wake"], (file) => nm[file])).toThrow(
			/\/app\/tmux: _pipe2 \(from libSystem\)/,
		);
	});
});

describe("functions newer than the deployment target", () => {
	const header = `
int     faccessat(int, const char *, int, int) __OSX_AVAILABLE_STARTING(__MAC_10_10, __IPHONE_8_0);
__API_AVAILABLE(macos(27.0), ios(27.0), tvos(27.0), watchos(27.0), visionos(27.0))
int     dup3(int, int, int);
__API_AVAILABLE(macos(27.0), ios(27.0))
int     pipe2(int [2], int);
mode_t  getumask(void) __API_AVAILABLE(macos(27.0), ios(27.0));
API_AVAILABLE(macos(12.0)) int newer_inline(void);
int     clock_gettime(clockid_t, struct timespec *) __OSX_AVAILABLE(10.12);
int     unannotated(void);
`;

	it("finds availability on the line before or on the declaration itself", () => {
		expect([...functionsNewerThan(header, "11.0")].sort()).toEqual(["dup3", "getumask", "newer_inline", "pipe2"]);
	});

	it("finds nothing newer than a recent target", () => {
		expect(functionsNewerThan(header, "27.0").size).toBe(0);
	});

	it("presets only the functions configure checks for, also in a loop", () => {
		const libevent = 'for ac_func in accept4 pipe pipe2 sendfile\ndo :\n  as_ac_var=`$as_echo "ac_cv_func_$ac_func"`';
		const tmux = 'if test "x$ac_cv_func_dup3" = xyes';
		expect(configurePresets(new Set(["pipe2", "dup3", "getumask", "pipe2x"]), [libevent, tmux])).toEqual({
			ac_cv_func_dup3: "no",
			ac_cv_func_pipe2: "no",
		});
	});
});
