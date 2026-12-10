import { beforeEach, describe, expect, it } from "vitest";
import { FORK_POLICY_DEFAULTS, forkPolicy } from "./fork-policy";
import { visibleGlobalSettings } from "../components/settings/settingsCatalog";

describe("fork policy", () => {
	beforeEach(() => { Object.assign(forkPolicy, FORK_POLICY_DEFAULTS); });

	it("ships with Cloud promotion hidden", () => {
		expect(FORK_POLICY_DEFAULTS.cloudPromotion).toBe(false);
	});

	it("hides the Billing settings page even for a signed-in self-serve org", () => {
		const context = { cloudEnabled: true, selfServeBilling: true, diagnostics: false, customCoder: false } as Parameters<typeof visibleGlobalSettings>[0];
		expect(visibleGlobalSettings(context).map((item) => item.id)).not.toContain("billing");
		forkPolicy.cloudPromotion = true;
		expect(visibleGlobalSettings(context).map((item) => item.id)).toContain("billing");
	});
});
