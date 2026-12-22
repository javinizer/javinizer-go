import { getErrorMessage } from '$lib/utils';
import type {
	BatchJobResponse,
	FileResultErrorCode,
	Movie,
	OperationMode,
	ProgressMessage,
	UpdateRequest,
	ReviewApplyOverrides,
} from '$lib/api/types';

export type OrganizeOperation = 'move' | 'copy' | 'hardlink' | 'softlink';
export type OrganizeStatus = 'idle' | 'organizing' | 'completed' | 'failed';

export interface ApplyRecoveryState {
	jobId: string;
	operation: 'organize' | 'update';
	preApplyGeneration?: number;
	acceptedApplyGeneration?: number;
	destination: string;
	operationMode?: string;
	skipNfo: boolean;
	skipDownload: boolean;
	overrides?: ReviewApplyOverrides;
	updateOptions?: UpdateRequest;
	failed: Record<string, string>;
	succeeded: string[];
	organizeOperation: OrganizeOperation;
	eligibleFilePaths: string[];
}

export interface FileStatus {
	recovery_warning?: string;
	status: string;
	error?: string;
	error_code?: FileResultErrorCode;
}

interface OrganizeControllerDeps {
	getJobId: () => string;
	getIsUpdateMode: () => boolean;
	getJob: () => BatchJobResponse | null;
	setJob: (job: BatchJobResponse, expectedJobId?: string, expectedGeneration?: number) => void;
	getDestinationPath: () => string;
	getOrganizeOperation: () => OrganizeOperation;
	getOperationMode: () => string;
	getEditedMovies: () => Map<string, Movie>;
	saveAllEdits: () => Promise<void>;
	getOrganizeStatus: () => OrganizeStatus;
	setOrganizeStatus: (status: OrganizeStatus) => void;
	setOrganizing: (organizing: boolean) => void;
	setOrganizeProgress: (progress: number) => void;
	getFileStatuses: () => Map<string, FileStatus>;
	getExpectedOrganizeFilePaths: () => string[];
	setExpectedOrganizeFilePaths: (paths: string[]) => void;
	clearWebSocketMessages: () => void;
	toastSuccess: (message: string, duration?: number) => void;
	toastError: (message: string, duration?: number) => void;
	toastInfo: (message: string, duration?: number) => void;
	recordApplyAccepted?: (generation: number) => void;
	recordApplyFailure?: (filePath: string, error?: string) => void;
	recordApplySuccess?: (filePath: string) => void;
	clearApplyRecovery?: () => void;
	onApplyRejected?: () => void;
	navigateBrowse: (applyGeneration?: number) => void;
	isCurrentOperation?: (jobId: string, generation: number) => boolean;
	getRouteGeneration?: () => number;
	api: {
		getBatchJob: (jobId: string, includeData?: boolean) => Promise<BatchJobResponse>;
		organizeBatchJob: (
			jobId: string,
			request: {
				destination: string;
				copy_only: boolean;
				link_mode?: 'hard' | 'soft';
				operation_mode?: OperationMode;
				skip_nfo?: boolean;
				skip_download?: boolean;
				overrides?: ReviewApplyOverrides;
				retry_file_paths?: string[];
				expected_apply_generation?: number;
			},
		) => Promise<unknown>;
		updateBatchJob: (jobId: string, request?: UpdateRequest) => Promise<unknown>;
	};
	pollIntervalMs?: number;
	pollTimeoutMs?: number;
	completionDelayMs?: number;
	redirectDelayMs?: number;
}

const KNOWN_VIDEO_OUTCOMES = new Set(['skipped', 'replaced', 'installed', 'same-file']);

function acceptedGeneration(response: unknown): number | undefined {
	if (!response || typeof response !== 'object' || !('apply_generation' in response)) return;
	const g = response.apply_generation;
	return typeof g === 'number' && Number.isSafeInteger(g) && g > 0 ? g : undefined;
}

function getOrganizeRequestOptions(operation: OrganizeOperation): {
	copyOnly: boolean;
	linkMode?: 'hard' | 'soft';
} {
	return {
		copyOnly: operation !== 'move',
		linkMode: operation === 'hardlink' ? 'hard' : operation === 'softlink' ? 'soft' : undefined,
	};
}

function getOrganizeEligibleFilePaths(batchJob: BatchJobResponse | null): string[] {
	if (!batchJob) return [];
	const excluded = batchJob.excluded || {};
	return Object.entries(batchJob.results || {})
		.filter(([fp, r]) => !excluded[fp] && r.status === 'completed' && !!r.movie)
		.map(([fp]) => fp);
}

const videoOutcomeStatus = (outcome?: string) =>
	outcome === 'skipped' ? 'skipped' : outcome === 'replaced' ? 'replaced' : 'success';

export function createOrganizeController(deps: OrganizeControllerDeps) {
	const pollIntervalMs = deps.pollIntervalMs ?? 1500;
	const pollTimeoutMs = deps.pollTimeoutMs ?? 10 * 60 * 1000;
	const completionDelayMs = deps.completionDelayMs ?? 800;
	const redirectDelayMs = deps.redirectDelayMs ?? 5000;

	let organizePollTimer: ReturnType<typeof setTimeout> | null = null;
	let organizeRunToken = 0;
	let ignoreWebSocketMessages = false;
	let activeApplyGeneration: number | undefined;
	let organizeCompletionTimer: ReturnType<typeof setTimeout> | null = null;
	let organizeRedirectTimer: ReturnType<typeof setTimeout> | null = null;

	let lastUpdateOptions: UpdateRequest | undefined;
	let lastSkipNfo = false;
	let lastSkipDownload = false;
	let lastOrganizeOverrides: ReviewApplyOverrides | undefined;
	let lastOrganizeOperation: OrganizeOperation = 'move';
	let lastDestination = '';
	let lastOperationMode = '';
	let lastApplyOperation: 'organize' | 'update' | null = null;
	let acceptedApplyGeneration: number | undefined;
	let hasLocalAttempt = false;
	let lastRecoveryFailedPaths: string[] = [];

	const clearTimer = (t: ReturnType<typeof setTimeout> | null) => {
		if (t !== null) clearTimeout(t);
		return null;
	};
	const clearOrganizePollTimer = () => {
		organizePollTimer = clearTimer(organizePollTimer);
	};
	const clearOrganizeCompletionTimer = () => {
		organizeCompletionTimer = clearTimer(organizeCompletionTimer);
		organizeRedirectTimer = clearTimer(organizeRedirectTimer);
	};
	const updateFileStatus = (filePath: string, status: FileStatus) =>
		deps.getFileStatuses().set(filePath, status);
	const isStaleOp = (jobId: string, gen: number) =>
		Boolean(deps.isCurrentOperation && !deps.isCurrentOperation(jobId, gen));
	const forgetRecoveryRetryPath = (filePath: string) => {
		lastRecoveryFailedPaths = lastRecoveryFailedPaths.filter((p) => p !== filePath);
	};

	function hasRetryContext(): boolean {
		return (
			lastApplyOperation !== null &&
			acceptedApplyGeneration !== undefined &&
			deps.getJob()?.apply_generation === acceptedApplyGeneration
		);
	}

	function revokeRetryContext() {
		lastApplyOperation = null;
		acceptedApplyGeneration = undefined;
		deps.clearApplyRecovery?.();
	}

	function confirmApplyReceipt(response: unknown) {
		const generation = acceptedGeneration(response);
		if (generation === undefined) {
			throw new Error(
				'The server did not confirm this apply attempt. Refresh the job, review the settings, and start a new attempt.',
			);
		}
		acceptedApplyGeneration = generation;
		deps.recordApplyAccepted?.(generation);
	}

	function reconcileTerminalResults(job: BatchJobResponse) {
		const expectedPaths = new Set(deps.getExpectedOrganizeFilePaths());
		const statuses = deps.getFileStatuses();
		for (const [filePath, result] of Object.entries(job.results ?? {})) {
			if (job.excluded?.[filePath] || !result.movie || !expectedPaths.has(filePath)) continue;
			const recoveryWarning =
				result.recovery_warning ||
				(activeApplyGeneration !== undefined && job.apply_generation === activeApplyGeneration
					? statuses.get(filePath)?.recovery_warning
					: undefined);
			if (recoveryWarning) {
				updateFileStatus(filePath, { status: 'success', recovery_warning: recoveryWarning });
				deps.recordApplySuccess?.(filePath);
				forgetRecoveryRetryPath(filePath);
			} else if (result.status === 'failed') {
				updateFileStatus(filePath, {
					status: 'failed',
					error: result.error,
					error_code: result.error_code,
				});
				deps.recordApplyFailure?.(filePath, result.error);
			} else if (
				result.status === 'completed' &&
				(statuses.get(filePath)?.status !== 'failed' ||
					(result.video_outcome && KNOWN_VIDEO_OUTCOMES.has(result.video_outcome)))
			) {
				updateFileStatus(filePath, { status: videoOutcomeStatus(result.video_outcome) });
				deps.recordApplySuccess?.(filePath);
				forgetRecoveryRetryPath(filePath);
			}
		}
	}

	function finalizeOrganizeSuccess(message?: string) {
		if (deps.getOrganizeStatus() !== 'organizing' || organizeCompletionTimer !== null) return;
		const completedApplyGeneration = activeApplyGeneration;
		clearOrganizePollTimer();
		ignoreWebSocketMessages = true;
		deps.setOrganizeProgress(100);

		organizeCompletionTimer = setTimeout(() => {
			organizeCompletionTimer = null;
			if (deps.getOrganizeStatus() !== 'organizing') return;

			deps.setOrganizeStatus('completed');
			deps.setOrganizing(false);

			const statuses = deps.getFileStatuses();
			if (statuses.size === 0) {
				for (const fp of deps.getExpectedOrganizeFilePaths())
					statuses.set(fp, { status: 'success' });
			}

			const values = Array.from(statuses.values());
			const failures = values.filter((s) => s.status === 'failed').length;
			const skipped = values.filter((s) => s.status === 'skipped').length;
			const warnings = values.flatMap((s) => (s.recovery_warning ? [s.recovery_warning] : []));
			if (warnings.length > 0) {
				if (failures === 0) deps.clearApplyRecovery?.();
				deps.toastInfo([...new Set(warnings)].join('\n'), 12000);
				return;
			}
			if (failures === 0 && skipped > 0) {
				deps.clearApplyRecovery?.();
				deps.toastInfo(
					`${skipped} file(s) skipped; their videos and metadata were left unchanged.`,
				);
				return;
			}
			if (failures === 0) {
				deps.clearApplyRecovery?.();
				const action = deps.getIsUpdateMode() ? 'updated' : 'organized';
				deps.toastSuccess(
					message || `All files ${action} successfully! Redirecting in 5 seconds...`,
					8000,
				);
				organizeRedirectTimer = setTimeout(
					() => deps.navigateBrowse(completedApplyGeneration),
					redirectDelayMs,
				);
			}
		}, completionDelayMs);
	}

	function finalizeOrganizeFailure(message: string) {
		if (deps.getOrganizeStatus() !== 'organizing') return;
		ignoreWebSocketMessages = true;
		clearOrganizePollTimer();
		clearOrganizeCompletionTimer();
		deps.setOrganizeStatus('failed');
		deps.setOrganizing(false);
		deps.toastError(message, 7000);
	}

	function startOrganizeCompletionPolling(
		operationJobId: string,
		operationGeneration: number,
		requestPending: () => boolean = () => false,
	) {
		const runToken = ++organizeRunToken;
		const isActiveRun = () => runToken === organizeRunToken;
		clearOrganizePollTimer();
		const startedAt = Date.now();
		let lastPollError: string | null = null;

		const pollOnce = async () => {
			if (!isActiveRun()) return;
			if (
				isStaleOp(operationJobId, operationGeneration) ||
				deps.getOrganizeStatus() !== 'organizing'
			) {
				clearOrganizePollTimer();
				return;
			}

			try {
				const latestJob = await deps.api.getBatchJob(operationJobId, true);
				if (!isActiveRun()) return;
				if (isStaleOp(operationJobId, operationGeneration)) {
					clearOrganizePollTimer();
					return;
				}
				deps.setJob(latestJob, operationJobId, operationGeneration);
				lastPollError = null;
				const generationIsCurrent =
					acceptedApplyGeneration !== undefined &&
					latestJob.apply_generation === acceptedApplyGeneration;
				activeApplyGeneration = generationIsCurrent ? acceptedApplyGeneration : undefined;

				if (generationIsCurrent) {
					const action = deps.getIsUpdateMode() ? 'Update' : 'Organization';
					if (
						latestJob.status === 'completed' ||
						latestJob.status === 'organized' ||
						latestJob.status === 'reverted'
					) {
						reconcileTerminalResults(latestJob);
						finalizeOrganizeSuccess(
							`${action} completed successfully! Redirecting in 5 seconds...`,
						);
						return;
					}
					if (latestJob.status === 'failed' || latestJob.status === 'cancelled') {
						reconcileTerminalResults(latestJob);
						finalizeOrganizeFailure(
							latestJob.status === 'failed'
								? `The ${action.toLowerCase()} job failed.`
								: `${action} was cancelled.`,
						);
						return;
					}
				}
			} catch (e) {
				lastPollError = getErrorMessage(e, String(e));
			}

			if (Date.now() - startedAt >= pollTimeoutMs) {
				const action = deps.getIsUpdateMode() ? 'Update' : 'Organization';
				const detail = lastPollError ? ` Last error: ${lastPollError}` : '';
				finalizeOrganizeFailure(`${action} timed out while waiting for completion.${detail}`);
				return;
			}

			if (isActiveRun()) organizePollTimer = setTimeout(() => void pollOnce(), pollIntervalMs);
		};

		if (requestPending()) organizePollTimer = setTimeout(() => void pollOnce(), pollIntervalMs);
		else void pollOnce();
		return runToken;
	}

	function prepareOrganizeRun(extraPaths: string[] = []) {
		organizeRunToken += 1;
		ignoreWebSocketMessages = false;
		activeApplyGeneration = undefined;
		deps.clearWebSocketMessages();
		deps.setOrganizeStatus('organizing');
		deps.setOrganizing(true);
		deps.setOrganizeProgress(0);
		deps.getFileStatuses().clear();
		const eligiblePaths = new Set(getOrganizeEligibleFilePaths(deps.getJob()));
		for (const fp of extraPaths) eligiblePaths.add(fp);
		deps.setExpectedOrganizeFilePaths(Array.from(eligiblePaths));
		clearOrganizePollTimer();
		clearOrganizeCompletionTimer();
	}

	async function runApplyAttempt(
		operationJobId: string,
		operationGeneration: number,
		retryPaths: string[],
		sendRequest: () => Promise<unknown>,
		failureLabel: string,
		onRejected?: () => void,
	) {
		prepareOrganizeRun(retryPaths);
		const operationToken = organizeRunToken;
		let requestPending = false;
		let pollingRunToken = operationToken;
		try {
			if (deps.getEditedMovies().size > 0) await deps.saveAllEdits();
			if (operationToken !== organizeRunToken || isStaleOp(operationJobId, operationGeneration))
				return;
			requestPending = true;
			const request = sendRequest();
			pollingRunToken = startOrganizeCompletionPolling(
				operationJobId,
				operationGeneration,
				() => requestPending,
			);
			const response = await request;
			requestPending = false;
			if (
				pollingRunToken !== organizeRunToken ||
				isStaleOp(operationJobId, operationGeneration) ||
				deps.getOrganizeStatus() !== 'organizing'
			) {
				return;
			}
			confirmApplyReceipt(response);
		} catch (e) {
			requestPending = false;
			if (
				pollingRunToken !== organizeRunToken ||
				isStaleOp(operationJobId, operationGeneration) ||
				ignoreWebSocketMessages ||
				deps.getOrganizeStatus() !== 'organizing'
			) {
				return;
			}
			revokeRetryContext();
			deps.setOrganizeStatus('failed');
			deps.setOrganizing(false);
			clearOrganizePollTimer();
			onRejected?.();
			deps.toastError(getErrorMessage(e, failureLabel), 7000);
		}
	}

	async function organizeAll(
		skipNfo?: boolean,
		skipDownload?: boolean,
		overrides?: ReviewApplyOverrides,
		retryPaths: string[] = [],
		operationOverride?: OrganizeOperation,
		destinationOverride?: string,
		modeOverride?: string,
		expectedApplyGeneration?: number,
	) {
		const operationJobId = deps.getJobId();
		const operationGeneration = deps.getRouteGeneration?.() ?? 0;
		hasLocalAttempt = true;
		lastApplyOperation = null;
		acceptedApplyGeneration = undefined;
		const operation = operationOverride ?? deps.getOrganizeOperation();
		const effectiveMode = modeOverride ?? deps.getOperationMode();
		const operationDestination = destinationOverride ?? deps.getDestinationPath();
		if (effectiveMode === 'organize' && !operationDestination.trim()) {
			deps.clearApplyRecovery?.();
			deps.toastError('Please enter a destination path');
			return;
		}
		lastSkipNfo = skipNfo ?? false;
		lastSkipDownload = skipDownload ?? false;
		lastOrganizeOverrides = structuredClone(overrides);
		lastDestination = operationDestination;
		lastOperationMode = effectiveMode;
		lastOrganizeOperation = operation;
		lastApplyOperation = 'organize';
		lastRecoveryFailedPaths = Array.from(new Set(retryPaths));

		const { copyOnly, linkMode } = getOrganizeRequestOptions(operation);
		await runApplyAttempt(
			operationJobId,
			operationGeneration,
			retryPaths,
			() =>
				deps.api.organizeBatchJob(operationJobId, {
					...(expectedApplyGeneration !== undefined
						? { expected_apply_generation: expectedApplyGeneration }
						: {}),
					destination: operationDestination,
					copy_only: copyOnly,
					link_mode: linkMode,
					operation_mode: effectiveMode as OperationMode,
					skip_nfo: skipNfo || false,
					skip_download: skipDownload || false,
					overrides: lastOrganizeOverrides,
					retry_file_paths: retryPaths.length > 0 ? retryPaths : undefined,
				}),
			'Failed to start organize',
			() => deps.onApplyRejected?.(),
		);
	}

	async function updateAll(
		options?: UpdateRequest,
		retryPaths: string[] = [],
		expectedApplyGeneration?: number,
	) {
		hasLocalAttempt = true;
		acceptedApplyGeneration = undefined;
		lastApplyOperation = 'update';
		const operationJobId = deps.getJobId();
		const operationGeneration = deps.getRouteGeneration?.() ?? 0;
		lastRecoveryFailedPaths = Array.from(new Set(retryPaths));
		lastUpdateOptions = structuredClone(options ?? {});

		await runApplyAttempt(
			operationJobId,
			operationGeneration,
			retryPaths,
			() =>
				deps.api.updateBatchJob(operationJobId, {
					...lastUpdateOptions,
					...(retryPaths.length > 0 ? { retry_file_paths: retryPaths } : {}),
					...(expectedApplyGeneration !== undefined
						? { expected_apply_generation: expectedApplyGeneration }
						: {}),
				}),
			'Failed to start update',
		);
	}

	async function retryFailed() {
		if (!hasRetryContext()) return;
		const retryPaths = Array.from(deps.getFileStatuses().entries())
			.filter(([, s]) => s.status === 'failed')
			.map(([fp]) => fp);
		if (retryPaths.length === 0) return;

		deps.toastInfo(
			`Retrying ${retryPaths.length} failed file${retryPaths.length > 1 ? 's' : ''}...`,
		);
		const allRetryPaths = Array.from(new Set([...lastRecoveryFailedPaths, ...retryPaths]));
		if (lastApplyOperation === 'update') {
			await updateAll(lastUpdateOptions, allRetryPaths, acceptedApplyGeneration);
		} else {
			await organizeAll(
				lastSkipNfo,
				lastSkipDownload,
				lastOrganizeOverrides,
				allRetryPaths,
				lastOrganizeOperation,
				lastDestination,
				lastOperationMode,
				acceptedApplyGeneration,
			);
		}
	}

	function handleWebSocketMessage(msg: ProgressMessage | undefined) {
		if (
			!msg ||
			ignoreWebSocketMessages ||
			msg.job_id !== deps.getJobId() ||
			deps.getOrganizeStatus() !== 'organizing' ||
			!hasRetryContext() ||
			activeApplyGeneration === undefined ||
			msg.apply_generation !== activeApplyGeneration
		) {
			return;
		}
		if (
			msg.progress !== undefined &&
			msg.progress !== null &&
			!msg.file_path &&
			msg.status === 'pending'
		) {
			deps.setOrganizeProgress(msg.progress);
		}
		if (!msg.file_path) return;
		if (msg.status === 'failed') {
			updateFileStatus(msg.file_path, { status: 'failed', error: msg.error });
			deps.recordApplyFailure?.(msg.file_path, msg.error);
			const fileName = msg.file_path.split(/[\\/]/).pop();
			const action = deps.getIsUpdateMode() ? 'update' : 'organize';
			deps.toastError(`Failed to ${action} ${fileName}: ${msg.error}`, 7000);
		} else if (msg.status === 'skipped') {
			updateFileStatus(msg.file_path, { status: 'skipped' });
		} else if (
			msg.status === 'organized' ||
			msg.status === 'updated' ||
			msg.status === 'replaced'
		) {
			const recoveryWarning =
				msg.recovery_warning || deps.getFileStatuses().get(msg.file_path)?.recovery_warning;
			updateFileStatus(msg.file_path, {
				status: msg.status === 'replaced' ? 'replaced' : 'success',
				...(recoveryWarning ? { recovery_warning: recoveryWarning } : {}),
			});
			deps.recordApplySuccess?.(msg.file_path);
			forgetRecoveryRetryPath(msg.file_path);
		}
	}

	function cleanup() {
		hasLocalAttempt = false;
		lastApplyOperation = null;
		acceptedApplyGeneration = undefined;
		organizeRunToken += 1;
		ignoreWebSocketMessages = true;
		activeApplyGeneration = undefined;
		clearOrganizePollTimer();
		clearOrganizeCompletionTimer();
	}

	function resumePolling(recovery?: ApplyRecoveryState) {
		const operationJobId = deps.getJobId();
		const operationGeneration = deps.getRouteGeneration?.() ?? 0;
		const job = deps.getJob();
		ignoreWebSocketMessages = false;
		activeApplyGeneration = job?.apply_generation;

		if (recovery) {
			lastApplyOperation = recovery.operation;
			acceptedApplyGeneration = acceptedGeneration({
				apply_generation: recovery.acceptedApplyGeneration,
			});
			lastSkipNfo = recovery.skipNfo;
			lastSkipDownload = recovery.skipDownload;
			lastOrganizeOverrides = structuredClone(recovery.overrides);
			lastDestination = recovery.destination;
			lastOperationMode = recovery.operationMode ?? '';
			lastOrganizeOperation = recovery.organizeOperation;
			lastRecoveryFailedPaths = Object.keys(recovery.failed);
			for (const [fp, r] of Object.entries(job?.results ?? {})) {
				if (r.status === 'failed' && !r.recovery_warning && r.movie)
					lastRecoveryFailedPaths.push(fp);
			}
			lastRecoveryFailedPaths = Array.from(new Set(lastRecoveryFailedPaths));
			lastUpdateOptions = structuredClone(recovery.updateOptions);
		}
		prepareOrganizeRun(recovery?.eligibleFilePaths ?? []);
		ignoreWebSocketMessages = false;
		activeApplyGeneration = job?.apply_generation;
		const statuses = deps.getFileStatuses();
		const eligiblePaths = new Set(deps.getExpectedOrganizeFilePaths());
		for (const fp of recovery?.succeeded ?? []) statuses.set(fp, { status: 'success' });
		for (const [fp, error] of Object.entries(recovery?.failed ?? {})) {
			statuses.set(fp, { status: 'failed', error });
		}
		for (const [fp, r] of Object.entries(job?.results ?? {})) {
			if (
				r.status === 'failed' &&
				!r.recovery_warning &&
				eligiblePaths.has(fp) &&
				!recovery?.failed[fp]
			) {
				statuses.set(fp, { status: 'failed', error: r.error, error_code: r.error_code });
			}
		}
		startOrganizeCompletionPolling(operationJobId, operationGeneration, undefined);
	}

	return {
		get hasApplyContext() {
			return hasLocalAttempt || lastApplyOperation !== null;
		},
		get hasRetryContext() {
			return hasRetryContext();
		},
		get retryOptions() {
			if (!hasRetryContext() || !lastApplyOperation) return null;
			return {
				operation: lastApplyOperation,
				acceptedApplyGeneration,
				organizeOperation: lastOrganizeOperation,
				destination: lastDestination,
				operationMode: lastOperationMode,
				skipNfo: lastSkipNfo,
				skipDownload: lastSkipDownload,
				overrides: lastOrganizeOverrides,
				updateOptions: lastUpdateOptions,
			};
		},
		organizeAll,
		updateAll,
		retryFailed,
		handleWebSocketMessage,
		cleanup,
		resumePolling,
	};
}
