import type { SettingsConfig } from '$lib/api/types';

export const SKIP_SENTINEL = '__skip__';

export function isSkipSentinel(list: string[]): boolean {
	return list.length === 1 && list[0] === SKIP_SENTINEL;
}

export type FieldStatus = 'inherited' | 'skipped' | 'custom';

export function getGlobalPriority(config: SettingsConfig | undefined | null): string[] {
	return config?.scrapers?.priority ?? [];
}

export function getFieldPriority(
	config: SettingsConfig | undefined | null,
	fieldKey: string,
): string[] {
	const fields = config?.metadata?.priority;
	if (fields) {
		const v = fields[fieldKey];
		if (v !== undefined && v !== null) {
			if (Array.isArray(v) && v.length === 0) {
				return getGlobalPriority(config);
			}
			return v;
		}
	}
	return getGlobalPriority(config);
}

export function isFieldOverridden(
	config: SettingsConfig | undefined | null,
	fieldKey: string,
): boolean {
	const fields = config?.metadata?.priority;
	if (!fields) return false;
	const v = fields[fieldKey];
	if (v === undefined || v === null) return false; // absent/null → inherit
	if (isSkipSentinel(v)) return true; // skipped → overridden
	if (Array.isArray(v) && v.length === 0) return false; // legacy [] → inherit
	return JSON.stringify(v) !== JSON.stringify(getGlobalPriority(config));
}

export function getFieldStatus(
	config: SettingsConfig | undefined | null,
	fieldKey: string,
): FieldStatus {
	const fields = config?.metadata?.priority;
	if (!fields) return 'inherited';
	const v = fields[fieldKey];
	if (v === undefined || v === null) return 'inherited';
	if (isSkipSentinel(v)) return 'skipped';
	if (Array.isArray(v) && v.length === 0) return 'inherited'; // legacy [] folds to inherit
	return JSON.stringify(v) !== JSON.stringify(getGlobalPriority(config)) ? 'custom' : 'inherited';
}

export function buildFieldPriorityOverride(
	config: SettingsConfig | undefined | null,
	fieldKey: string,
	priority: string[],
): Record<string, string[]> {
	const base = { ...(config?.metadata?.priority ?? {}) };
	const global = getGlobalPriority(config);
	if (priority.length === 0) {
		base[fieldKey] = [SKIP_SENTINEL]; // "Remove all" → suppress (checked first so an empty
	} else if (JSON.stringify(priority) === JSON.stringify(global)) {
		delete base[fieldKey]; // inherit = key absent (NOT [])
	} else {
		base[fieldKey] = [...priority]; // differs — store verbatim
	}
	return base;
}

export function applyEnabledReorderToFull(
	fullPriority: string[],
	newEnabledOrder: string[],
): string[] {
	const allowed = new Set(fullPriority);
	const reorderedEnabled = newEnabledOrder.filter((name) => allowed.has(name));
	const enabledSet = new Set(reorderedEnabled);
	const disabled = fullPriority.filter((name) => !enabledSet.has(name));
	return [...reorderedEnabled, ...disabled];
}
