import { describe, it, expect } from 'vitest';
import {
	computeJobProgress,
	isTerminalStatus,
	nextOrganizeProgress,
	selectLatestJobCounts,
} from './job-progress';
import type { ProgressMessage } from '$lib/api/types';

const msg = (overrides: Partial<ProgressMessage> = {}): ProgressMessage => ({
	job_id: 'job-1',
	file_index: 0,
	file_path: '/path/to/file.mkv',
	status: 'running',
	progress: 0,
	message: '',
	...overrides,
});

const runningMsgs = (count: number, progress: number, status = 'running') =>
	Object.fromEntries(
		Array.from({ length: count }, (_, i) => {
			const key = String.fromCharCode(97 + i);
			return [key, msg({ file_path: key, status, progress })];
		}),
	);

describe('isTerminalStatus', () => {
	it.each([
		['completed', true],
		['failed', true],
		['cancelled', true],
		['organized', true],
		['updated', true],
		['reverted', true],
		['success', true],
		['error', true],
		['gone', true],
		['conflict', true],
		['COMPLETED', true],
		['organization_completed', true],
		['update_completed', true],
		['ORGANIZATION_COMPLETED', true],
		['UPDATE_COMPLETED', true],
		['running', false],
		['pending', false],
		[null, false],
		[undefined, false],
	])('isTerminalStatus(%j) -> %s', (status, want) => {
		expect(isTerminalStatus(status)).toBe(want);
	});
});

describe('computeJobProgress', () => {
	it.each([
		['non-running partial', {}, 66, 99, false, 31, 47],
		['non-running zero', {}, 66, 0, false, 0, 0],
		['non-running complete', {}, 66, 0, false, 66, 100],
		['non-running capped >100%', {}, 10, 0, false, 12, 100],
		['non-running totalFiles=0', {}, 0, 42, false, 0, 42],
		['running 1 active 50%', runningMsgs(1, 50), 66, 0, true, 31, 48],
		['running 5 active 50%', runningMsgs(5, 50), 66, 0, true, 31, 51],
		['running 5 active 100%', runningMsgs(5, 100), 66, 0, true, 31, 55],
		['running capped at 100%', runningMsgs(5, 100), 10, 0, true, 8, 100],
		['running no active', {}, 66, 0, true, 31, 47],
		['running undefined map', undefined, 66, 0, true, 31, 47],
		['running finished > total', {}, 10, 0, true, 12, 100],
		[
			'running clamps >100 and <0',
			{ a: msg({ file_path: 'a', progress: 150 }), b: msg({ file_path: 'b', progress: -10 }) },
			66,
			0,
			true,
			30,
			47,
		],
		[
			'running ignores terminal success/error',
			{
				...runningMsgs(4, 100, 'success'),
				e: msg({ file_path: 'e', status: 'error', progress: 100 }),
			},
			10,
			0,
			true,
			5,
			50,
		],
		['running totalFiles=0', {}, 0, 42, true, 0, 42],
	] as const)('%s -> %i', (_name, messages, total, rest, running, finished, want) => {
		expect(computeJobProgress(messages, total, rest, running, finished)).toBe(want);
	});

	it('keeps organize progress monotonic from 0 to 100 without pegging early', () => {
		const files = Array.from({ length: 10 }, (_, i) => `f${i + 1}.mp4`);
		const makeOrg = (done: number) => {
			const m: Record<string, ProgressMessage> = {};
			for (let i = 0; i < done; i++)
				m[files[i]] = msg({ file_path: files[i], status: 'organized', progress: 100 });
			if (done < 10)
				m[files[done]] = msg({ file_path: files[done], status: 'pending', progress: 0 });
			return m;
		};
		expect(computeJobProgress(makeOrg(1), 10, 0, true, 1)).toBe(10);
		expect(computeJobProgress(makeOrg(5), 10, 0, true, 5)).toBe(50);
		let prev = 0;
		for (let done = 1; done <= 10; done++) {
			const res = computeJobProgress(makeOrg(done), 10, 0, done < 10, done);
			expect(res).toBeGreaterThanOrEqual(prev);
			prev = res;
		}
		expect(prev).toBe(100);
		expect(computeJobProgress(makeOrg(10), 10, 100, false, 10)).toBe(100);
	});
});

describe('nextOrganizeProgress', () => {
	it.each([
		[100, 0, 0],
		[50, 0, 0],
		[0, 0, 0],
		[0, 25, 25],
		[25, 50, 50],
		[50, 75, 75],
		[75, 100, 100],
		[50, 25, null],
		[100, 1, null],
		[50, 50, null],
		[100, 100, null],
		[50, -10, null],
		[0, -1, null],
	])('nextOrganizeProgress(%i, %i) -> %j', (cur, next, want) => {
		expect(nextOrganizeProgress(cur, next)).toBe(want);
	});

	it('models full two-run sequence with reset', () => {
		let bar = 0;
		const observed = [100, 0, 25, 50, 75, 100].map((next) => {
			const applied = nextOrganizeProgress(bar, next);
			if (applied !== null) bar = applied;
			return bar;
		});
		expect(observed).toEqual([100, 0, 25, 50, 75, 100]);
	});
});

describe('selectLatestJobCounts', () => {
	it('returns null for empty history, other jobs, or non-authoritative totals', () => {
		expect(selectLatestJobCounts([], 'job-1')).toBeNull();
		expect(selectLatestJobCounts([msg({ job_id: 'other', total_files: 8 })], 'job-1')).toBeNull();
		for (const total of [undefined, null, 0, -1, NaN, '12']) {
			expect(
				selectLatestJobCounts(
					[msg({ total_files: total as number | undefined, completed: 7 })],
					'job-1',
				),
			).toBeNull();
		}
	});

	it('selects by arrival order without mutating input and preserves positive-number predicate', () => {
		const messages = Object.freeze([
			Object.freeze(msg({ total_files: 20, completed: 18, failed: 1, file_index: 100 })),
			Object.freeze(
				msg({
					total_files: 10,
					completed: 2,
					failed: 3,
					file_path: '',
					status: 'pending',
					progress: 0,
				}),
			),
			Object.freeze(msg({ job_id: 'other', total_files: 30, completed: 30 })),
			Object.freeze(msg({ total_files: 0, completed: 9 })),
			Object.freeze(msg()),
		]);
		expect(selectLatestJobCounts(messages, 'job-1')).toEqual({
			totalFiles: 10,
			completed: 2,
			failed: 3,
		});
		expect(messages[0].completed).toBe(18);
		expect(
			selectLatestJobCounts([msg({ total_files: Infinity, completed: -1, failed: NaN })], 'job-1'),
		).toEqual({ totalFiles: Infinity, completed: -1, failed: NaN });
	});

	it.each([
		{ completed: undefined, failed: undefined },
		{ completed: null, failed: null },
		{ completed: 0, failed: 0 },
	])('treats missing or zero counts as zero: %j', (counts) => {
		const messages = [
			msg({ total_files: 10, completed: 8, failed: 2 }),
			msg({ total_files: 10, ...counts } as Partial<ProgressMessage>),
		];
		expect(selectLatestJobCounts(messages, 'job-1')).toEqual({
			totalFiles: 10,
			completed: 0,
			failed: 0,
		});
	});
});
