import { beforeEach, describe, expect, it } from "vitest";
import { FORK_POLICY_DEFAULTS, forkPolicy } from "./fork-policy";
import { visibleGlobalSettings } from "../components/settings/settingsCatalog";
import { isCloudSignInConfigured } from "./cloud-session";
import { buildSettingsCommands } from "./palette-registry";

describe("fork policy", () => {
	beforeEach(() => { Object.assign(forkPolicy, FORK_POLICY_DEFAULTS); });

	it("ships with Cloud promotion hidden", () => {
		expect(FORK_POLICY_DEFAULTS.cloudPromotion).toBe(false);
	});

	it("ships with Orchestrator Cloud off, so sign-in reads as not configured even with a client id", () => {
		expect(FORK_POLICY_DEFAULTS.cloud).toBe(false);
		expect(isCloudSignInConfigured("client_123")).toBe(false);
		forkPolicy.cloud = true;
		expect(isCloudSignInConfigured("client_123")).toBe(true);
	});

	it("keeps Settings → Remote hosts and its palette entries with Orchestrator Cloud off (fork#352)", () => {
		const context = { cloudEnabled: false, selfServeBilling: false, diagnostics: false, customCoder: false } as Parameters<typeof visibleGlobalSettings>[0];
		expect(visibleGlobalSettings(context).map((item) => item.id)).toContain("remoteHosts");
		const ids = buildSettingsCommands(((key: string) => key) as never, { developerMode: false, diagnostics: false }).map((item) => item.id);
		expect(ids).toEqual(expect.arrayContaining(["setting:remote-hosts", "setting:saved-hosts"]));
	});

	it("hides the Billing settings page even for a signed-in self-serve org", () => {
		const context = { cloudEnabled: true, selfServeBilling: true, diagnostics: false, customCoder: false } as Parameters<typeof visibleGlobalSettings>[0];
		expect(visibleGlobalSettings(context).map((item) => item.id)).not.toContain("billing");
		forkPolicy.cloudPromotion = true;
		expect(visibleGlobalSettings(context).map((item) => item.id)).toContain("billing");
	});
});
