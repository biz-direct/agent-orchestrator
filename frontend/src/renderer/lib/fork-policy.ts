/**
 * Fork policy switches for upstream surfaces the fork keeps in the tree but
 * does not show. Read the property at use, never copy it: tests flip it.
 */
export const FORK_POLICY_DEFAULTS = Object.freeze({
	/**
	 * Cloud promotion: move-to-cloud suggestions, upgrade and try-cloud nudges,
	 * free-hour offers, "Continue in Cloud" and the Billing settings page
	 * (upstream #9666, #8535, #9159). Cloud sign-in itself stays available.
	 */
	cloudPromotion: false,
});

export const forkPolicy: { cloudPromotion: boolean } = { ...FORK_POLICY_DEFAULTS };
