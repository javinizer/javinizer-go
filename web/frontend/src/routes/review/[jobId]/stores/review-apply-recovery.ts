import type {
	BatchJobResponse,
	ReviewApplyOverrides,
	VideoCollisionDecision,
} from '$lib/api/types';
import type {
	ApplyRecoveryState,
	FileStatus,
	OrganizeOperation,
} from '../logic/organize-controller';
import { validRecoveryOptions } from './review-apply-controls';

const ORGANIZE_OPERATIONS: OrganizeOperation[] = ['move', 'copy', 'hardlink', 'softlink'];
const OPERATION_MODES = [
	'organize',
	'in-place',
	'in-place-norenamefolder',
	'metadata-artwork',
	'preview',
];

export const applyRecoveryKey = (targetJobId: string) =>
	`javinizer.review.applyRecovery.${targetJobId}`;

export const videoCollisionsKey = (targetJobId: string) =>
	`javinizer.review.videoCollisions.${targetJobId}`;

export interface ApplyRecoveryStore {
	read(targetJobId: string): ApplyRecoveryState | null;
	write(recovery: ApplyRecoveryState): boolean;
	clear(targetJobId: string): boolean;
	owns(targetJobId: string): boolean;
	writeOwned(recovery: ApplyRecoveryState): void;
	clearOwned(targetJobId: string): void;
}

export function createApplyRecoveryStore(deps: {
	isBrowser: () => boolean;
	getJob: () => BatchJobResponse | null;
}): ApplyRecoveryStore {
	const failedRecoveryWrites = new Set<string>();
	const recoveryWriteSnapshots = new Map<string, string | null>();

	function clear(targetJobId: string): boolean {
		if (!deps.isBrowser()) return true;
		try {
			sessionStorage.removeItem(applyRecoveryKey(targetJobId));
			return true;
		} catch {
			return false;
		}
	}

	function read(targetJobId: string): ApplyRecoveryState | null {
		if (!deps.isBrowser() || failedRecoveryWrites.has(targetJobId)) return null;
		try {
			const raw = sessionStorage.getItem(applyRecoveryKey(targetJobId));
			if (!raw) return null;
			const parsed = JSON.parse(raw) as Partial<ApplyRecoveryState>;
			if (
				parsed.jobId !== targetJobId ||
				(parsed.operation !== 'organize' && parsed.operation !== 'update') ||
				typeof parsed.skipNfo !== 'boolean' ||
				typeof parsed.skipDownload !== 'boolean' ||
				(parsed.operation === 'organize' &&
					(!ORGANIZE_OPERATIONS.includes(parsed.organizeOperation as OrganizeOperation) ||
						typeof parsed.destination !== 'string' ||
						!OPERATION_MODES.includes(parsed.operationMode ?? ''))) ||
				(parsed.preApplyGeneration !== undefined &&
					(typeof parsed.preApplyGeneration !== 'number' ||
						!Number.isSafeInteger(parsed.preApplyGeneration) ||
						parsed.preApplyGeneration < 0)) ||
				typeof parsed.acceptedApplyGeneration !== 'number' ||
				!Number.isSafeInteger(parsed.acceptedApplyGeneration) ||
				parsed.acceptedApplyGeneration <= 0 ||
				(parsed.operation === 'update' && !validRecoveryOptions(parsed.updateOptions)) ||
				(parsed.overrides !== undefined && !validRecoveryOptions(parsed.overrides)) ||
				(parsed.eligibleFilePaths !== undefined && !Array.isArray(parsed.eligibleFilePaths)) ||
				(parsed.succeeded !== undefined && !Array.isArray(parsed.succeeded))
			) {
				clear(targetJobId);
				return null;
			}
			const job = deps.getJob();
			if (job?.id !== targetJobId || job.apply_generation !== parsed.acceptedApplyGeneration)
				return null;
			recoveryWriteSnapshots.set(targetJobId, raw);
			const failed = parsed.failed && typeof parsed.failed === 'object' ? parsed.failed : {};
			const eligibleFilePaths = Array.isArray(parsed.eligibleFilePaths)
				? parsed.eligibleFilePaths.filter(
						(filePath): filePath is string => typeof filePath === 'string',
					)
				: [];
			const succeeded = Array.isArray(parsed.succeeded)
				? parsed.succeeded.filter((filePath): filePath is string => typeof filePath === 'string')
				: [];
			return {
				jobId: parsed.jobId,
				operation: parsed.operation,
				preApplyGeneration: parsed.preApplyGeneration,
				acceptedApplyGeneration: parsed.acceptedApplyGeneration,
				operationMode: parsed.operationMode,
				destination: typeof parsed.destination === 'string' ? parsed.destination : '',
				skipNfo: parsed.skipNfo,
				skipDownload: parsed.skipDownload,
				organizeOperation: (parsed.organizeOperation as OrganizeOperation | undefined) ?? 'move',
				overrides: parsed.overrides,
				updateOptions: parsed.updateOptions,
				failed: failed as Record<string, string>,
				succeeded,
				eligibleFilePaths,
			};
		} catch {
			clear(targetJobId);
			return null;
		}
	}

	function write(recovery: ApplyRecoveryState): boolean {
		if (!deps.isBrowser()) return true;
		let previousRecord: string | null | undefined;
		try {
			previousRecord = sessionStorage.getItem(applyRecoveryKey(recovery.jobId));
		} catch {
			// Unreadable storage is not proof that no older authority exists.
		}
		try {
			const raw = JSON.stringify(recovery);
			sessionStorage.setItem(applyRecoveryKey(recovery.jobId), raw);
			recoveryWriteSnapshots.set(recovery.jobId, raw);
			failedRecoveryWrites.delete(recovery.jobId);
			return true;
		} catch {
			failedRecoveryWrites.add(recovery.jobId);
			const removed = clear(recovery.jobId);
			if (previousRecord === null || removed) {
				recoveryWriteSnapshots.set(recovery.jobId, null);
				return true;
			}
			recoveryWriteSnapshots.delete(recovery.jobId);
			return false;
		}
	}

	function owns(targetJobId: string): boolean {
		if (!deps.isBrowser()) return true;
		try {
			if (
				recoveryWriteSnapshots.has(targetJobId) &&
				sessionStorage.getItem(applyRecoveryKey(targetJobId)) ===
					recoveryWriteSnapshots.get(targetJobId)
			)
				return true;
		} catch {
			// A delayed callback cannot revoke or overwrite an unreadable owner.
		}
		failedRecoveryWrites.add(targetJobId);
		recoveryWriteSnapshots.delete(targetJobId);
		return false;
	}

	function writeOwned(recovery: ApplyRecoveryState): void {
		if (owns(recovery.jobId)) write(recovery);
	}

	function clearOwned(targetJobId: string): void {
		failedRecoveryWrites.add(targetJobId);
		if (owns(targetJobId)) clear(targetJobId);
		recoveryWriteSnapshots.delete(targetJobId);
	}

	return { read, write, clear, owns, writeOwned, clearOwned };
}

export function readVideoCollisionDecisions(
	targetJobId: string,
	isBrowser: boolean,
): Record<string, VideoCollisionDecision> {
	if (!isBrowser) return {};
	const saved = sessionStorage.getItem(videoCollisionsKey(targetJobId));
	if (!saved) return {};
	const parsed = JSON.parse(saved);
	if (validRecoveryOptions({ video_collision_decisions: parsed })) {
		return parsed as Record<string, VideoCollisionDecision>;
	}
	return {};
}

export function writeVideoCollisionDecisions(
	targetJobId: string,
	decisions: Record<string, VideoCollisionDecision>,
	isBrowser: boolean,
): void {
	if (!isBrowser) return;
	sessionStorage.setItem(videoCollisionsKey(targetJobId), JSON.stringify(decisions));
}

export function collectFailedApplyPaths(params: {
	job: BatchJobResponse | null;
	fileStatuses: Map<string, FileStatus>;
	recovery?: ApplyRecoveryState | null;
	currentCommittedWarning: (path: string) => string | undefined;
}): string[] {
	const { job, fileStatuses, recovery, currentCommittedWarning } = params;
	const paths = new Set(Object.keys(recovery?.failed ?? {}));
	for (const [path, status] of fileStatuses) {
		if (status.status === 'failed') paths.add(path);
	}
	for (const [path, result] of Object.entries(job?.results ?? {})) {
		if (result.status === 'failed' && !result.recovery_warning && result.movie) paths.add(path);
	}
	return Array.from(paths).filter(
		(path) =>
			!job?.excluded?.[path] &&
			!job?.results?.[path]?.recovery_warning &&
			!fileStatuses.get(path)?.recovery_warning &&
			!currentCommittedWarning(path),
	);
}

export function buildVideoCollisionRequest(params: {
	retryOptions:
		| {
				operation: 'organize' | 'update';
				destination: string;
				operationMode?: string;
				organizeOperation: OrganizeOperation;
				overrides?: ReviewApplyOverrides;
		  }
		| ApplyRecoveryState
		| null;
	failedPaths: string[];
	currentOverrides: ReviewApplyOverrides;
	destinationPath: string;
	effectiveOperationMode: string;
	organizeOperation: OrganizeOperation;
}) {
	const {
		retryOptions,
		failedPaths,
		currentOverrides,
		destinationPath,
		effectiveOperationMode,
		organizeOperation,
	} = params;
	if (retryOptions?.operation === 'organize') {
		return {
			destination: retryOptions.destination,
			operation_mode: retryOptions.operationMode as ReviewApplyOverrides['operation_mode'],
			copy_only: retryOptions.organizeOperation !== 'move',
			link_mode:
				retryOptions.organizeOperation === 'hardlink'
					? ('hard' as const)
					: retryOptions.organizeOperation === 'softlink'
						? ('soft' as const)
						: undefined,
			retry_file_paths: failedPaths,
			overrides: {
				...retryOptions.overrides,
				video_collision_policy: currentOverrides.video_collision_policy,
				video_collision_decisions: Object.fromEntries(
					Object.entries(currentOverrides.video_collision_decisions ?? {}).filter(([path]) =>
						failedPaths.includes(path),
					),
				),
			},
		};
	}
	return {
		destination: destinationPath,
		operation_mode: effectiveOperationMode as ReviewApplyOverrides['operation_mode'],
		copy_only: organizeOperation !== 'move',
		link_mode:
			organizeOperation === 'hardlink'
				? ('hard' as const)
				: organizeOperation === 'softlink'
					? ('soft' as const)
					: undefined,
		overrides: currentOverrides,
	};
}
