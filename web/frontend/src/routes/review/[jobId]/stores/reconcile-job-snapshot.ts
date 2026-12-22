import type { BatchJobResponse, FileResult } from '$lib/api/types';

const hasRevision = (revision: number | undefined): revision is number =>
	Number.isSafeInteger(revision) && revision! >= 0;

export function acceptsResultSnapshot(
	current: FileResult | undefined,
	incoming: FileResult,
): boolean {
	if (!current) return true;
	if (current.result_id && incoming.result_id !== current.result_id) return false;
	if (hasRevision(current.revision)) {
		return hasRevision(incoming.revision) && incoming.revision >= current.revision;
	}
	return true; // Historical payloads without any revision retain legacy behavior.
}

export function reconcileJobSnapshot(
	current: BatchJobResponse | null,
	incoming: BatchJobResponse | null,
): BatchJobResponse | null {
	if (!current || !incoming || current.id !== incoming.id) return incoming;
	const results = { ...incoming.results };
	for (const [path, previous] of Object.entries(current.results ?? {})) {
		const next = results[path];
		if (next && !acceptsResultSnapshot(previous, next)) results[path] = previous;
	}
	return { ...incoming, results };
}
