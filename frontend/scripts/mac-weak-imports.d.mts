// Type declarations for mac-weak-imports.mjs, a plain ESM module that
// build-tmux.mjs runs directly and forge.config.ts imports.
export interface WeakImport {
	symbol: string;
	library: string;
}
export declare function parseWeakImports(nmOutput: string): WeakImport[];
export declare function unsafeWeakImports(imports: WeakImport[]): WeakImport[];
export declare function assertNoUnsafeWeakImports(files: string[], readNm?: (file: string) => string): void;
export declare function packagedNativeFiles(resourcesPath: string): string[];
export declare function functionsNewerThan(headerText: string, target: string): Set<string>;
export declare function sdkFunctionsNewerThan(sdkPath: string, target: string): Set<string>;
export declare function configurePresets(newer: Iterable<string>, configureScripts: string[]): Record<string, string>;
