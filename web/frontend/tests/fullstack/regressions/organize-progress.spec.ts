import { rmSync } from 'node:fs';
import { join } from 'node:path';
import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	submitOrganize,
	waitForJobCompletion,
	seedInputFiles,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	openProgressWebSocket,
	ORGANIZE_TERMINAL_STATUSES,
	type ProgressFrame,
} from '../helpers';

const FILE_COUNT = 12;

function specFixtureNames(): string[] {
	return Array.from({ length: FILE_COUNT }, (_, i) => `GOOD-${String(i + 2).padStart(3, '0')}.mp4`);
}

function cleanupSpecFixtures(): void {
	for (const name of specFixtureNames()) {
		rmSync(join(DEFAULT_INPUT_DIR, name), { force: true });
	}
}

test.describe('Organize WebSocket progress: bar advances per file (no 0→100 jump)', () => {
	test('a multi-file organize emits intermediate pending WS progress before the terminal 100%', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const names = specFixtureNames();
		await seedInputFiles(names);
		const files = names.map((n) => `${DEFAULT_INPUT_DIR}/${n}`);

		try {
			const job_id = await submitScrape(request, { files });
			const scraped = await waitForJobCompletion(request, job_id);
			expect(
				scraped.status,
				'precondition: multi-file scrape must complete so the apply phase has eligible items',
			).toBe('completed');
			expect(
				Object.keys(scraped.results).length,
				'precondition: all seeded files must produce a scrape result',
			).toBe(FILE_COUNT);

			const { frames, terminal, close } = await openProgressWebSocket(page, job_id);
			try {
				await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/org-progress-${Date.now()}`);

				await Promise.race([terminal, new Promise<void>((resolve) => setTimeout(resolve, 20_000))]);

				await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });
			} finally {
				await close();
			}

			const hasPending = frames.some((f) => f.status === 'pending');
			expect(
				hasPending,
				`a multi-file organize must emit at least one pending WS progress frame — got ${JSON.stringify(frames)}`,
			).toBe(true);

			const terminalFrames = frames.filter((f) =>
				(ORGANIZE_TERMINAL_STATUSES as readonly string[]).includes(f.status),
			);
			expect(
				terminalFrames.length,
				'a terminal organization_completed/update_completed frame must be delivered',
			).toBeGreaterThanOrEqual(1);
			expect(terminalFrames[0].progress, 'terminal frame must report progress=100').toBe(100);
		} finally {
			cleanupSpecFixtures();
		}
	});

	test('delivered pending organize progresses are strictly increasing (monotonic delivery)', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const names = specFixtureNames();
		await seedInputFiles(names);
		const files = names.map((n) => `${DEFAULT_INPUT_DIR}/${n}`);

		try {
			const job_id = await submitScrape(request, { files });
			await waitForJobCompletion(request, job_id);

			const { frames, terminal, close } = await openProgressWebSocket(page, job_id);
			try {
				await submitOrganize(
					request,
					job_id,
					`${DEFAULT_OUTPUT_DIR}/org-progress-mono-${Date.now()}`,
				);
				await Promise.race([terminal, new Promise<void>((resolve) => setTimeout(resolve, 20_000))]);
				await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });
			} finally {
				await close();
			}

			const pending = frames.filter((f) => f.status === 'pending' && !f.file_path);
			expect(
				pending.length,
				'a multi-file organize must emit at least one pending frame',
			).toBeGreaterThanOrEqual(1);
			for (let i = 1; i < pending.length; i++) {
				expect(
					pending[i].progress,
					`pending progress must be strictly increasing — frame ${i} (${pending[i].progress}) regressed below frame ${i - 1} (${pending[i - 1].progress}); full sequence: ${JSON.stringify(pending.map((p) => p.progress))}`,
				).toBeGreaterThan(pending[i - 1].progress);
			}
		} finally {
			cleanupSpecFixtures();
		}
	});
});
