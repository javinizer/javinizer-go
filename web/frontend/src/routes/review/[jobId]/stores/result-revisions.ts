import type { FileResult } from '$lib/api/types';

export function patchResultRevisions(
	results: Record<string, FileResult>,
	revisions?: Record<string, number>,
	targetPath?: string,
	fallbackRevision?: number,
): void {
	if (revisions && Object.keys(revisions).length > 0) {
		const resultToPath = new Map(Object.entries(results).map(([fp, r]) => [r.result_id, fp]));
		for (const [rid, revision] of Object.entries(revisions)) {
			const fp = resultToPath.get(rid);
			if (fp && results[fp]) {
				results[fp] = { ...results[fp], revision };
			}
		}
	} else if (fallbackRevision !== undefined && targetPath && results[targetPath]) {
		results[targetPath] = { ...results[targetPath], revision: fallbackRevision };
	}
}
