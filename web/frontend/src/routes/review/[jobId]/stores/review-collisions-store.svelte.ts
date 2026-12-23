import * as m from '$lib/paraglide/messages';
import { apiClient } from '$lib/api/client';
import { defineGetters } from '$lib/stores/reactive';
import { getErrorMessage } from '$lib/utils';
import type {
	BatchJobResponse,
	Config,
	ReviewApplyOverrides,
	VideoCollision,
	VideoCollisionDecision,
	VideoCollisionReport,
} from '$lib/api/types';
import type { ApplyRecoveryState, OrganizeOperation } from '../logic/organize-controller';
import {
	buildVideoCollisionRequest,
	readVideoCollisionDecisions,
	writeVideoCollisionDecisions,
} from './review-apply-recovery';

type RetryOptions = Parameters<typeof buildVideoCollisionRequest>[0]['retryOptions'];

export interface ReviewCollisionsStoreDeps {
	getBrowser: () => boolean;
	getJobId: () => string;
	getJob: () => BatchJobResponse | null;
	getConfig: () => Config | null;
	getCanOrganize: () => boolean;
	getEditedMoviesSize: () => number;
	getIsUpdateMode: () => boolean;
	getOrganizing: () => boolean;
	getDestinationPath: () => string;
	getOrganizeOperation: () => OrganizeOperation;
	getEffectiveOperationMode: () => string;
	getRetryOptions: () => RetryOptions;
	getFailedApplyPaths: (recovery?: ApplyRecoveryState | null) => string[];
	buildReviewOverrides: () => ReviewApplyOverrides;
}

export function createReviewCollisionsStore(deps: ReviewCollisionsStoreDeps) {
	let decisions = $state<Record<string, VideoCollisionDecision>>({});
	let report = $state<VideoCollisionReport | null>(null);
	let pending = $state(false);
	let pendingJob = $state('');
	let epoch = 0;
	let error = $state<string | null>(null);
	let signature = $state('');
	let attemptSignature = $state('');
	let decisionsJobId = $state('');

	function request() {
		const retryOptions = deps.getRetryOptions();
		const failedPaths =
			retryOptions?.operation === 'organize'
				? deps.getFailedApplyPaths('failed' in retryOptions ? retryOptions : null)
				: [];
		return buildVideoCollisionRequest({
			retryOptions,
			failedPaths,
			currentOverrides: deps.buildReviewOverrides(),
			destinationPath: deps.getDestinationPath(),
			effectiveOperationMode: deps.getEffectiveOperationMode(),
			organizeOperation: deps.getOrganizeOperation(),
		});
	}

	function currentSignature(): string {
		const job = deps.getJob();
		return JSON.stringify([
			deps.getJobId(),
			job?.apply_generation,
			request(),
			job?.excluded,
			Object.values(job?.results ?? {}).map((result) => [result.file_path, result.revision]),
			deps.getConfig()?.output,
		]);
	}

	function blocked(): boolean {
		return (
			!deps.getIsUpdateMode() &&
			deps.getCanOrganize() &&
			deps.getEffectiveOperationMode() !== 'metadata-artwork' &&
			(deps.getEditedMoviesSize() > 0 ||
				!report ||
				(pending && pendingJob === deps.getJobId()) ||
				!!error ||
				report.unresolved > 0 ||
				signature !== currentSignature())
		);
	}

	function invalidate(options: { clearReport?: boolean; clearSignaturesOnly?: boolean } = {}) {
		if (options.clearSignaturesOnly) {
			signature = '';
			attemptSignature = '';
			return;
		}
		epoch += 1;
		pending = false;
		attemptSignature = '';
		signature = '';
		if (options.clearReport) {
			report = null;
			error = null;
		}
	}

	async function review() {
		if (deps.getOrganizing() || deps.getEditedMoviesSize() > 0) return;
		const targetJobId = deps.getJobId();
		const myEpoch = ++epoch;
		pendingJob = targetJobId;
		attemptSignature = currentSignature();
		pending = true;
		if (decisionsJobId !== targetJobId) {
			error = null;
		}
		try {
			if (decisionsJobId !== targetJobId) {
				decisionsJobId = targetJobId;
				decisions = readVideoCollisionDecisions(targetJobId, deps.getBrowser());
			}
			const sig = currentSignature();
			attemptSignature = sig;
			const nextReport = await apiClient.reviewVideoCollisions(targetJobId, request());
			if (deps.getJobId() !== targetJobId || myEpoch !== epoch) return;
			report = nextReport;
			signature = sig;
			error = null;
		} catch (err) {
			if (deps.getJobId() === targetJobId && myEpoch === epoch)
				error = getErrorMessage(err, m.review_video_review_failed());
		} finally {
			if (myEpoch === epoch) pending = false;
		}
	}

	async function decide(item: VideoCollision, policy: 'fail' | 'skip' | 'replace') {
		if (deps.getOrganizing()) return;
		const selected = item.selected_source
			? report?.items.find(
					(candidate) => candidate.source === item.selected_source && !candidate.selected_source,
				)
			: item;
		if (!selected) return;
		const next = { ...decisions };
		if (policy === 'fail') delete next[selected.source];
		else
			next[selected.source] = {
				source: selected.source,
				destination: selected.destination,
				policy,
				review_token: selected.review_token ?? '',
			};
		decisions = next;
		try {
			writeVideoCollisionDecisions(deps.getJobId(), next, deps.getBrowser());
		} catch {
			error = m.review_retry_storage_unavailable();
			return;
		}
		await review();
	}

	$effect(() => {
		const sig = currentSignature();
		if (
			!deps.getCanOrganize() ||
			deps.getEditedMoviesSize() > 0 ||
			deps.getIsUpdateMode() ||
			deps.getOrganizing() ||
			(pending && pendingJob === deps.getJobId()) ||
			deps.getEffectiveOperationMode() === 'metadata-artwork' ||
			(!deps.getDestinationPath() && deps.getEffectiveOperationMode() === 'organize') ||
			attemptSignature === sig
		)
			return;
		const timer = setTimeout(() => void review(), 250);
		return () => clearTimeout(timer);
	});

	return defineGetters(
		{ request, currentSignature, isBlocked: blocked, invalidate, review, decide },
		{
			report: () => (decisionsJobId === deps.getJobId() ? report : null),
			pending: () => pending && pendingJob === deps.getJobId(),
			error: () =>
				deps.getEditedMoviesSize() > 0
					? m.review_video_save_first()
					: decisionsJobId === deps.getJobId()
						? error
						: null,
			blocked: () => blocked(),
			decisions: () => decisions,
		},
	);
}
