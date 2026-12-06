import { getCreditFailureKind } from '../logic/credit-guidance';
import { ApiError } from '$lib/api/clients/common';
import { translateErrorCode } from '$lib/i18n/api-messages';
import type {
	ArrayMergeStrategy,
	BatchJobResponse,
	FileResult,
	ReviewApplyOverrides,
	ScalarMergeStrategy,
} from '$lib/api/types';
import type { ApplyRecoveryState } from '../logic/organize-controller';
import { isAbortError } from './review-load-state';

export type ReviewMergePreset = 'conservative' | 'gap-fill' | 'aggressive';

export interface ReviewApplyControlState {
	destinationPath: string;
	forceOverwrite: boolean;
	preserveNfo: boolean;
	skipNfo: boolean;
	skipDownload: boolean;
	overwriteExistingMedia: boolean;
	applyPreset?: ReviewMergePreset;
	applyScalarStrategy: ScalarMergeStrategy;
	applyArrayStrategy: ArrayMergeStrategy;
}

export function hydrateReviewApplyControls(job: BatchJobResponse): ReviewApplyControlState {
	const plan = job.apply_plan;
	return {
		destinationPath: plan ? (plan.destination ?? '') : (job.destination ?? ''),
		forceOverwrite: false,
		preserveNfo: false,
		skipNfo: plan?.nfo_output === 'skip',
		skipDownload: plan?.media_policy === 'skip',
		overwriteExistingMedia: plan?.media_policy === 'replace',
		applyPreset: plan?.merge?.source_preset,
		applyScalarStrategy: plan?.merge?.scalar_strategy ?? 'prefer-nfo',
		applyArrayStrategy: plan?.merge?.array_strategy ?? 'merge',
	};
}

export function shouldHydrateReviewApplyControls(
	hydratedJobId: string | null,
	job: BatchJobResponse,
	routeJobId: string,
): boolean {
	return job.id === routeJobId && hydratedJobId !== job.id;
}

export function withCustomReviewMergeStrategy(
	state: ReviewApplyControlState,
	change: { scalar?: ScalarMergeStrategy; array?: ArrayMergeStrategy },
): ReviewApplyControlState {
	return {
		...state,
		applyScalarStrategy: change.scalar ?? state.applyScalarStrategy,
		applyArrayStrategy: change.array ?? state.applyArrayStrategy,
		applyPreset: undefined,
	};
}

export function buildReviewApplyOverrides(
	state: ReviewApplyControlState,
	isUpdateMode: boolean,
	operationMode: ReviewApplyOverrides['operation_mode'],
): ReviewApplyOverrides {
	const overrides: ReviewApplyOverrides = {
		operation_mode: operationMode,
		destination: state.destinationPath,
		skip_nfo: state.skipNfo,
		skip_download: state.skipDownload,
		overwrite_existing_media: state.overwriteExistingMedia,
	};
	if (isUpdateMode) {
		overrides.preset = state.applyPreset;
		overrides.scalar_strategy = state.applyScalarStrategy;
		overrides.array_strategy = state.applyArrayStrategy;
		overrides.force_overwrite = state.forceOverwrite;
		overrides.preserve_nfo = state.preserveNfo;
	}
	return overrides;
}

export function formatReviewLoadError(error: unknown, fallback: string): string | null {
	if (!error || isAbortError(error)) return null;
	if (error instanceof ApiError) {
		const detail = error.message.trim().slice(0, 240);
		return translateErrorCode(error.code ?? '', error.params ?? null, detail || fallback);
	}
	return fallback;
}

export function isApplyInProgress(job: BatchJobResponse): boolean {
	const activeFileCount = Object.keys(job.results ?? {}).filter(
		(filePath) => !job.excluded?.[filePath],
	).length;
	return (
		(job.status === 'running' &&
			(job.update || (activeFileCount > 0 && job.completed + job.failed >= activeFileCount))) ||
		(job.status === 'completed' && job.failed > 0)
	);
}

export function shouldClearUnstartedApplyRecovery(
	loadedJob: Pick<BatchJobResponse, 'status' | 'failed' | 'apply_generation'>,
	recovery: Pick<ApplyRecoveryState, 'preApplyGeneration' | 'failed' | 'succeeded'>,
	localApplyPending: boolean,
): boolean {
	if (localApplyPending) return false;
	const hasRecordedApplyOutcome =
		Object.keys(recovery.failed).length > 0 || recovery.succeeded.length > 0;
	return (
		!hasRecordedApplyOutcome &&
		(loadedJob.status === 'failed' ||
			loadedJob.status === 'cancelled' ||
			(loadedJob.status === 'completed' && loadedJob.failed > 0)) &&
		recovery.preApplyGeneration !== undefined &&
		loadedJob.apply_generation === recovery.preApplyGeneration
	);
}

export function isCreditBlockedResult(result: FileResult): boolean {
	return getCreditFailureKind(result) !== null;
}

export function getApplyEligibleFilePaths(batchJob: BatchJobResponse | null): string[] {
	if (!batchJob) return [];
	return Object.entries(batchJob.results ?? {})
		.filter(
			([filePath, result]) =>
				!batchJob.excluded?.[filePath] && result.status === 'completed' && !!result.movie,
		)
		.map(([filePath]) => filePath);
}

export function validRecoveryOptions(value: unknown): boolean {
	if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
	const options = value as Record<string, unknown>;
	for (const key of [
		'force_overwrite',
		'preserve_nfo',
		'overwrite_existing_media',
		'skip_nfo',
		'skip_download',
	]) {
		if (options[key] !== undefined && typeof options[key] !== 'boolean') return false;
	}
	const choices: Record<string, string[]> = {
		video_collision_policy: ['fail', 'skip', 'replace'],
		preset: ['conservative', 'gap-fill', 'aggressive'],
		scalar_strategy: [
			'prefer-nfo',
			'prefer-scraper',
			'preserve-existing',
			'fill-missing-only',
			'merge-arrays',
		],
		array_strategy: ['merge', 'replace'],
		operation_mode: [
			'organize',
			'in-place',
			'in-place-norenamefolder',
			'metadata-artwork',
			'preview',
		],
	};
	for (const [key, allowed] of Object.entries(choices)) {
		if (options[key] !== undefined && !allowed.includes(options[key] as string)) return false;
	}
	if (options.destination !== undefined && typeof options.destination !== 'string') return false;
	if (
		options.retry_file_paths !== undefined &&
		(!Array.isArray(options.retry_file_paths) ||
			options.retry_file_paths.some((path) => typeof path !== 'string'))
	)
		return false;
	if (options.video_collision_decisions !== undefined) {
		if (
			!options.video_collision_decisions ||
			typeof options.video_collision_decisions !== 'object' ||
			Array.isArray(options.video_collision_decisions)
		)
			return false;
		for (const [path, raw] of Object.entries(options.video_collision_decisions)) {
			if (!raw || typeof raw !== 'object') return false;
			const decision = raw as Record<string, unknown>;
			if (
				decision.source !== path ||
				typeof decision.destination !== 'string' ||
				typeof decision.review_token !== 'string' ||
				!['fail', 'skip', 'replace'].includes(decision.policy as string)
			)
				return false;
		}
	}
	return options.overrides === undefined || validRecoveryOptions(options.overrides);
}
