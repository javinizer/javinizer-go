import type { BatchApplyPlan, Config, NFOOutputPolicy, OperationMode } from '$lib/api/types';
import { hasNoOutput, normalizeApplyPlan, normalizePersistedApplyPlan } from '$lib/apply-plan';
import type { BrowseBootstrap } from '$lib/browse-bootstrap';

export const STORAGE_KEY_SCRAPE_STATE = 'javinizer_browse_scrape_state';
export const STORAGE_KEY_PROFILE = 'javinizer_selected_profile';
export const STORAGE_KEY_INPUT = 'javinizer_input_path';
export const STORAGE_KEY_OUTPUT = 'javinizer_output_path';
export const STORAGE_KEY_RECURSIVE = 'javinizer_filebrowser_recursive';
export const STORAGE_KEY_PLANS = 'javinizer_browse_plans';

type RememberedPlan = BatchApplyPlan & { nfoOverride?: NFOOutputPolicy };

function readRememberedPlans(): Record<string, RememberedPlan> {
	try {
		const parsed: unknown = JSON.parse(localStorage.getItem(STORAGE_KEY_PLANS) ?? '{}');
		if (parsed && typeof parsed === 'object' && !Array.isArray(parsed))
			return parsed as Record<string, RememberedPlan>;
	} catch {}
	return {};
}

export function readRememberedPlan(profileId: string): BatchApplyPlan | null {
	try {
		const saved = readRememberedPlans()[profileId];
		if (!saved) return null;
		const { nfoOverride: _, ...plan } = saved;
		return hasNoOutput(plan) ? normalizeApplyPlan(plan) : normalizePersistedApplyPlan(plan);
	} catch {
		return null;
	}
}

export function readNFOOverride(profileId: string): NFOOutputPolicy | undefined {
	const value = readRememberedPlans()[profileId]?.nfoOverride;
	return value === 'write' || value === 'skip' ? value : undefined;
}

export function rememberPlan(
	profileId: string,
	plan: BatchApplyPlan,
	nfoOverride?: NFOOutputPolicy,
): void {
	try {
		localStorage.setItem(
			STORAGE_KEY_PLANS,
			JSON.stringify({ ...readRememberedPlans(), [profileId]: { ...plan, nfoOverride } }),
		);
	} catch {}
}

export function readStoredProfile(): string {
	try {
		return (localStorage.getItem(STORAGE_KEY_PROFILE) ?? '').trim();
	} catch {
		return '';
	}
}

export function saveStoredProfile(id: string): void {
	try {
		if (id) {
			localStorage.setItem(STORAGE_KEY_PROFILE, id);
		} else {
			localStorage.removeItem(STORAGE_KEY_PROFILE);
		}
	} catch {}
}

export function readInitialSelectedProfileId(browseBootstrap?: BrowseBootstrap | null): string {
	if (typeof sessionStorage !== 'undefined') {
		try {
			const raw = sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE);
			if (raw) {
				const saved = JSON.parse(raw) as { selectedProfileId?: unknown };
				if (typeof saved.selectedProfileId === 'string') {
					return saved.selectedProfileId.trim();
				}
			}
		} catch {}
	}
	if (
		typeof browseBootstrap?.selectedProfileId === 'string' &&
		browseBootstrap.selectedProfileId.trim()
	) {
		return browseBootstrap.selectedProfileId.trim();
	}
	return readStoredProfile();
}

export function readStoredPath(key: string): string | null {
	try {
		return localStorage.getItem(key);
	} catch {
		return null;
	}
}

export function saveStoredPath(key: string, path: string): void {
	try {
		localStorage.setItem(key, path);
	} catch {}
}

export function sameSelection(a: string[], b: string[]): boolean {
	if (a.length !== b.length) return false;
	const setB = new Set(b);
	return a.every((f) => setB.has(f));
}

export function resolveSettingsOperationMode(config: Config | null | undefined): OperationMode {
	if (config) {
		const mode = config.output?.operation_mode;
		if (mode && typeof mode === 'string') {
			return mode as OperationMode;
		}
	}
	return 'organize';
}

export function isBrowseInPlaceImplied(
	destinationPath: string,
	initialPath: string,
	config: Config | null | undefined,
): boolean {
	if (destinationPath.trim() === '' || destinationPath.trim() !== initialPath.trim()) return false;
	const output = config?.output;
	if (output?.folder_format) return false;
	if (output?.subfolder_format && output.subfolder_format.length > 0) return false;
	return true;
}

export function resolveEffectiveBrowseMode(params: {
	isInPlaceImplied: boolean;
	operationModeOverride: OperationMode;
	operationModeOverrideTouched: boolean;
	config: Config | null | undefined;
}): OperationMode {
	const { isInPlaceImplied, operationModeOverride, operationModeOverrideTouched, config } = params;
	if (
		isInPlaceImplied &&
		(operationModeOverride === 'organize' || operationModeOverride === 'in-place')
	) {
		return 'in-place-norenamefolder';
	}
	return operationModeOverrideTouched
		? operationModeOverride
		: resolveSettingsOperationMode(config);
}
