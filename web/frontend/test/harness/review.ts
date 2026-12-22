import type { QueryClient } from '@tanstack/svelte-query';
import { createTestQueryClient } from '$lib/test-setup';
import type { BatchJobResponse, FileResult } from '$lib/api/types';
import { makeBatchJob, makeFileResult, makeMovie } from '$lib/test-fixtures';

export function createReviewTestClient(clients?: QueryClient[]): QueryClient {
	const client = createTestQueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	clients?.push(client);
	return client;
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
