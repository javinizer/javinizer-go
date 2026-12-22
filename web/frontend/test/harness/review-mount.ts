import { waitFor } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { expect } from 'vitest';
import type { createReviewState } from '../../src/routes/review/[jobId]/stores/review-state.svelte';
import { renderWithQuery } from './dom';
import { createReviewTestClient } from './review';
import Harness from './ReviewStateHarness.svelte';

export async function mountReviewState(
	opts: {
		jobId?: string;
		fromJobs?: boolean;
		destination?: string;
		clients?: QueryClient[];
	} = {},
) {
	const jobId = opts.jobId ?? 'a';
	const client = createReviewTestClient(opts.clients);
	let state!: ReturnType<typeof createReviewState>;
	const view = renderWithQuery(
		Harness,
		{
			jobId,
			...(opts.fromJobs !== undefined ? { fromJobs: opts.fromJobs } : {}),
			capture: (s: ReturnType<typeof createReviewState>) => {
				state = s;
			},
		},
		client,
	);
	await waitFor(() => expect(state.job?.id).toBe(jobId));
	if (opts.destination !== undefined) state.destinationPath = opts.destination;
	return { client, state, view };
}
