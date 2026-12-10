export type RendererException = { type: string; frames: Array<{ function: string; filename?: string; lineno?: number; colno?: number; debug_id?: string }> };

export const AGENT_SWITCH_FAILURE_PRODUCTION_ENABLED = true;

/**
 * Fork policy: every analytics, error-reporting and crash-reporting surface is
 * OFF until the user explicitly opts in. Schema v3 marks a record written by an
 * explicit choice (or the off default). v1/v2 records predate that rule: their
 * `events_enabled` may only reflect the old packaged default, so they are read
 * as off and the user must opt in again.
 */
export const TELEMETRY_DEFAULT_ENABLED = false;

export type TelemetryPolicyDiskRecord = {
	schema_version: 3;
	events_enabled: boolean;
	consent_generation: string;
	updated_at: string;
};

export type TelemetryPolicySnapshot = {
	eventsEnabled: boolean;
	consentGeneration: string;
	updatedAt: string;
	acknowledged: boolean;
};

export type TelemetryPolicyApplyState = "applied" | "cleanup_pending" | "cleanup_failed";

export type TelemetryPolicyView = TelemetryPolicySnapshot & {
	state: TelemetryPolicyApplyState;
	environmentVeto: boolean;
	durabilitySupported: boolean;
	reason?: "environment_veto" | "durability_unsupported" | "release_blocked" | "invalid_authority" | "cleanup_failed";
};

export type RendererTelemetryCapture = {
	consentGeneration: string;
	kind: "exception" | "message" | "breadcrumb";
	message: string;
	level?: "fatal" | "error" | "warning" | "info";
	tags?: Record<string, string>;
	exception?: RendererException & { causes?: RendererException[] };
};

export type RendererTelemetryCaptureInput = Omit<RendererTelemetryCapture, "consentGeneration">;

export const TELEMETRY_POLICY_CHANGED_CHANNEL = "telemetry:policyChanged";
export const TELEMETRY_CLEAR_RENDERER_QUEUES_CHANNEL = "telemetry:clearRendererQueues";
export const TELEMETRY_RENDERER_QUEUES_CLEARED_CHANNEL = "telemetry:rendererQueuesCleared";

export type RendererTelemetryQueuePurgeRequest = { requestId: string };
export type RendererTelemetryQueuePurgeResult = { requestId: string; ok: boolean };

export type TelemetryPolicyParseResult =
	| { ok: true; record: TelemetryPolicyDiskRecord }
	| { ok: false; reason: "invalid_record" };

const GENERATION = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
const RECORD_KEYS_V1 = ["consent_generation", "events_enabled", "schema_version", "updated_at"];
const RECORD_KEYS_V2 = ["consent_generation", "consent_production_enabled", "events_enabled", "schema_version", "updated_at"];

export function parseTelemetryPolicyDiskRecord(raw: string): TelemetryPolicyParseResult {
	if (raw.length === 0 || raw.length > 4096) return { ok: false, reason: "invalid_record" };
	let value: unknown;
	try {
		value = JSON.parse(raw);
	} catch {
		return { ok: false, reason: "invalid_record" };
	}
	if (!value || typeof value !== "object" || Array.isArray(value)) return { ok: false, reason: "invalid_record" };
	const record = value as Record<string, unknown>;
	const keys = Object.keys(record).sort();
	// A v3 record written before the upstream b0c87f4 sync still carries consent_production_enabled.
	const hasLegacyConsentKey = keys.includes("consent_production_enabled");
	const expectedKeys = record.schema_version === 1 ? RECORD_KEYS_V1
		: record.schema_version === 2 ? RECORD_KEYS_V2
		: record.schema_version === 3 ? (hasLegacyConsentKey ? RECORD_KEYS_V2 : RECORD_KEYS_V1)
		: null;
	if (!expectedKeys || keys.length !== expectedKeys.length || keys.some((key, index) => key !== expectedKeys[index])) {
		return { ok: false, reason: "invalid_record" };
	}
	if (typeof record.events_enabled !== "boolean") {
		return { ok: false, reason: "invalid_record" };
	}
	if (hasLegacyConsentKey && typeof record.consent_production_enabled !== "boolean") {
		return { ok: false, reason: "invalid_record" };
	}
	if (typeof record.consent_generation !== "string" || !GENERATION.test(record.consent_generation)) {
		return { ok: false, reason: "invalid_record" };
	}
	if (typeof record.updated_at !== "string" || !isCanonicalTimestamp(record.updated_at)) {
		return { ok: false, reason: "invalid_record" };
	}
	return { ok: true, record: {
		schema_version: 3,
		// Only a v3 record can carry an explicit opt-in; see TELEMETRY_DEFAULT_ENABLED.
		events_enabled: record.schema_version === 3 ? record.events_enabled : TELEMETRY_DEFAULT_ENABLED,
		consent_generation: record.consent_generation,
		updated_at: record.updated_at,
	} };
}

function isCanonicalTimestamp(value: string): boolean {
	const timestamp = Date.parse(value);
	return Number.isFinite(timestamp) && new Date(timestamp).toISOString() === value;
}

export function telemetryPolicySnapshot(record: TelemetryPolicyDiskRecord, acknowledged: boolean): TelemetryPolicySnapshot {
	return {
		eventsEnabled: record.events_enabled,
		consentGeneration: record.consent_generation,
		updatedAt: record.updated_at,
		acknowledged,
	};
}

export function telemetryPolicyRetryable(view: TelemetryPolicyView): boolean {
	return view.state !== "applied" && view.durabilitySupported;
}
