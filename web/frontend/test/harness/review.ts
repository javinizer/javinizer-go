import type { QueryClient } from '@tanstack/svelte-query';
import { vi } from 'vitest';
import type { BatchJobResponse, FileResult, Movie, UpdateRequest } from '$lib/api/types';
import { makeBatchJob, makeFileResult, makeMovie } from '$lib/test-fixtures';
import { createTrackedQueryClient } from './dom';

export function createReviewTestClient(clients?: QueryClient[]): QueryClient {
	return createTrackedQueryClient(clients);
}

export function makeSingleReviewJob(
	id = 'a',
	overrides: {
		filePath?: string;
		title?: string;
		destination?: string;
		applyGeneration?: number;
		result?: Partial<FileResult>;
		job?: Partial<BatchJobResponse>;
	} = {},
): BatchJobResponse {
	const filePath = overrides.filePath ?? '/synthetic/movie.mp4';
	return makeBatchJob({
		id,
		status: 'completed',
		apply_generation: overrides.applyGeneration ?? 0,
		destination: overrides.destination ?? '/synthetic/output',
		results: {
			[filePath]: makeFileResult({
				file_path: filePath,
				result_id: id,
				movie_id: id,
				status: 'completed',
				revision: 1,
				movie: makeMovie({
					id,
					title: overrides.title ?? 'Original title',
					actresses: [],
					credits: [],
				}),
				...overrides.result,
			}),
		},
		...overrides.job,
	});
}

interface OrganizeDepsOverrides {
	jobId?: string;
	job?: BatchJobResponse | null;
	isUpdateMode?: boolean;
	organizeBatchJob?: (...args: any[]) => Promise<any>;
	updateBatchJob?: (jobId: string, request?: UpdateRequest) => Promise<void>;
	clearApplyRecovery?: () => void;
}

export function makeOrganizeControllerDeps(overrides: OrganizeDepsOverrides = {}) {
	let currentJob: BatchJobResponse | null =
		overrides.job === undefined
			? makeBatchJob({
					status: 'organizing',
					total_files: 1,
					completed: 1,
					destination: '/out',
					apply_generation: 0,
				})
			: overrides.job;
	const fileStatuses = new Map<
		string,
		{ status: string; error?: string; recovery_warning?: string }
	>();
	let expectedPaths: string[] = [];
	const calls = {
		setJob: [] as BatchJobResponse[],
		setOrganizeStatus: [] as string[],
		setOrganizeProgress: [] as number[],
		toastSuccess: [] as string[],
		toastInfo: [] as string[],
		toastError: [] as string[],
		navigateBrowse: 0,
	};
	const deps = {
		getJobId: () => overrides.jobId ?? 'job-1',
		getIsUpdateMode: () => overrides.isUpdateMode ?? false,
		getJob: () => currentJob,
		setJob: (job: BatchJobResponse) => {
			calls.setJob.push(job);
			currentJob = job;
		},
		getDestinationPath: () => '/out',
		getOrganizeOperation: () => 'move' as const,
		getOperationMode: () => 'organize',
		getEditedMovies: () => new Map<string, Movie>(),
		saveAllEdits: () => Promise.resolve(),
		getOrganizeStatus: () => 'organizing' as const,
		setOrganizeStatus: (s: string) => calls.setOrganizeStatus.push(s),
		setOrganizing: () => {},
		clearApplyRecovery: overrides.clearApplyRecovery ?? (() => {}),
		setOrganizeProgress: (p: number) => calls.setOrganizeProgress.push(p),
		getFileStatuses: () => fileStatuses,
		getExpectedOrganizeFilePaths: () => expectedPaths,
		setExpectedOrganizeFilePaths: (paths: string[]) => {
			expectedPaths = paths;
		},
		clearWebSocketMessages: () => {},
		toastSuccess: (m: string) => calls.toastSuccess.push(m),
		toastError: (m: string) => calls.toastError.push(m),
		toastInfo: (m: string) => calls.toastInfo.push(m),
		recordApplySuccess: vi.fn(),
		navigateBrowse: () => {
			calls.navigateBrowse++;
		},
		api: {
			getBatchJob: async () =>
				currentJob ??
				makeBatchJob({
					status: 'organizing',
					total_files: 1,
					completed: 1,
					destination: '/out',
					apply_generation: 0,
				}),
			organizeBatchJob:
				overrides.organizeBatchJob ??
				vi.fn(async () => ({ apply_generation: (currentJob?.apply_generation ?? 0) + 1 })),
			updateBatchJob: overrides.updateBatchJob ?? (async () => undefined),
		},
		pollIntervalMs: 5,
		pollTimeoutMs: 60_000,
		completionDelayMs: 0,
		redirectDelayMs: 0,
	};
	return { deps, calls, fileStatuses };
}
