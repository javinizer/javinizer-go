import type { ProgressMessage } from '$lib/api/types';

export function selectLatestJobCounts(
	messages: readonly ProgressMessage[],
	jobId: string,
): { totalFiles: number; completed: number; failed: number } | null {
	for (let i = messages.length - 1; i >= 0; i--) {
		const message = messages[i];
		if (
			message.job_id === jobId &&
			typeof message.total_files === 'number' &&
			message.total_files > 0
		) {
			return {
				totalFiles: message.total_files,
				completed: message.completed ?? 0,
				failed: message.failed ?? 0,
			};
		}
	}
	return null;
}

export const TERMINAL_STATUSES = new Set([
	'completed',
	'failed',
	'cancelled',
	'organized',
	'skipped',
	'replaced',
	'updated',
	'organization_completed',
	'update_completed',
	'reverted',
	'success',
	'error',
	'gone',
	'conflict',
]);

export function isTerminalStatus(status: string | null | undefined): boolean {
	if (!status) return false;
	return TERMINAL_STATUSES.has(status.toLowerCase());
}

export function computeJobProgress(
	messagesByFile: Record<string, ProgressMessage> | undefined,
	totalFiles: number,
	restProgress: number,
	isRunning: boolean,
	finishedCount: number,
): number {
	if (totalFiles === 0) return restProgress;

	if (!isRunning) {
		return Math.min(Math.round((finishedCount / totalFiles) * 100), 100);
	}

	if (!messagesByFile || Object.keys(messagesByFile).length === 0) {
		return Math.min(Math.round((finishedCount / totalFiles) * 100), 100);
	}

	let activeProgress = 0;
	for (const m of Object.values(messagesByFile)) {
		if (!isTerminalStatus(m.status)) {
			activeProgress += Math.max(0, Math.min(100, m.progress));
		}
	}

	const total = Math.max(totalFiles, 1);
	return Math.min(Math.round(((finishedCount + activeProgress / 100) / total) * 100), 100);
}

export function nextOrganizeProgress(current: number, next: number): number | null {
	if (next === 0 || next > current) return next;
	return null;
}
