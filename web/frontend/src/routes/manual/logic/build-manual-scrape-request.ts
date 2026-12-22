import type { BatchApplyPlan, BatchScrapeRequest, OperationMode } from '$lib/api/types';
import { normalizePersistedApplyPlan } from '$lib/apply-plan';

export type InputClass = 'auto' | 'manual-id' | 'manual-url';

export interface ManualRow {
	filePath: string;
	input: string;
}

export interface ManualScrapeOptions {
	show_offline_evidence?: boolean;
	apply_plan?: BatchApplyPlan;
	destination?: string;
	operation_mode?: OperationMode;
	selected_scrapers?: string[];
	force?: boolean;
	preset?: 'conservative' | 'gap-fill' | 'aggressive';
	scalar_strategy?: BatchScrapeRequest['scalar_strategy'];
	array_strategy?: BatchScrapeRequest['array_strategy'];
	update?: boolean;
	profile_id?: string;
}

export function classifyInput(input: string): InputClass {
	const trimmed = input.trim();
	if (trimmed === '') return 'auto';
	if (/^https?:\/\//i.test(trimmed)) return 'manual-url';
	return 'manual-id';
}

export function mergeManualInputs(
	stored: Record<string, string>,
	files: string[],
): Record<string, string> {
	const merged: Record<string, string> = {};
	for (const f of files) {
		const v = stored[f];
		if (v !== undefined && v.trim() !== '') {
			merged[f] = v;
		}
	}
	return merged;
}

export function buildManualScrapeRequest(
	rows: ManualRow[],
	opts: ManualScrapeOptions,
): BatchScrapeRequest {
	const files: string[] = [];
	const manual_inputs: Record<string, string> = {};
	for (const row of rows) {
		files.push(row.filePath);
		const trimmed = row.input.trim();
		if (trimmed !== '') {
			manual_inputs[row.filePath] = trimmed;
		}
	}
	const intent = opts.apply_plan
		? { apply_plan: normalizePersistedApplyPlan(opts.apply_plan) }
		: {
				destination: opts.destination,
				operation_mode: opts.operation_mode,
				update: opts.update,
				preset: opts.preset,
				scalar_strategy: opts.scalar_strategy,
				array_strategy: opts.array_strategy,
			};
	const profileId = opts.profile_id?.trim();
	return {
		files,
		...(opts.show_offline_evidence ? { show_offline_evidence: true } : {}),
		...(profileId ? { profile_id: profileId } : {}),
		strict: false,
		force: opts.force ?? false,
		...intent,
		...(opts.selected_scrapers !== undefined ? { selected_scrapers: opts.selected_scrapers } : {}),
		manual_inputs: Object.keys(manual_inputs).length > 0 ? manual_inputs : undefined,
	};
}
