import type { BatchJobResponse } from '$lib/api/types';

export function getRevertibleOperationCount(
	job: Pick<BatchJobResponse, 'operation_count' | 'reverted_count'> & { noop_count?: number },
): number {
	return Math.max(0, job.operation_count - (job.reverted_count ?? 0) - (job.noop_count ?? 0));
}
