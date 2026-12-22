import { rmSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	ORGANIZE_TERMINAL_STATUSES,
	loginAgainstRealBackend,
	openProgressWebSocket,
	seedInputFiles,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FILE_COUNT = 12;
const fixtureNames = () =>
	Array.from({ length: FILE_COUNT }, (_, i) => `GOOD-${String(i + 2).padStart(3, '0')}.mp4`);

async function runMultiFileOrganize(page: Page, request: APIRequestContext, destPrefix: string) {
	await loginAgainstRealBackend(request);
	const names = fixtureNames();
	await seedInputFiles(names);
	try {
		const scraped = await waitForJobCompletion(
			request,
			await submitScrape(request, { files: names.map((n) => `${DEFAULT_INPUT_DIR}/${n}`) }),
		);
		expect(scraped.status).toBe('completed');
		expect(Object.keys(scraped.results)).toHaveLength(FILE_COUNT);
		const { frames, terminal, close } = await openProgressWebSocket(page, scraped.id);
		try {
			await submitOrganize(
				request,
				scraped.id,
				`${DEFAULT_OUTPUT_DIR}/${destPrefix}-${Date.now()}`,
			);
			await Promise.race([terminal, new Promise<void>((r) => setTimeout(r, 20_000))]);
			await waitForJobCompletion(request, scraped.id, { timeoutMs: 30_000 });
		} finally {
			await close();
		}
		return frames;
	} finally {
		for (const name of names) rmSync(join(DEFAULT_INPUT_DIR, name), { force: true });
	}
}

test.describe('Organize WebSocket progress: bar advances per file (no 0→100 jump)', () => {
	test('a multi-file organize emits intermediate pending WS progress before the terminal 100%', async ({
		page,
		request,
	}) => {
		const frames = await runMultiFileOrganize(page, request, 'org-progress');
		expect(frames.some((f) => f.status === 'pending')).toBe(true);
		const terminalFrames = frames.filter((f) =>
			(ORGANIZE_TERMINAL_STATUSES as readonly string[]).includes(f.status),
		);
		expect(terminalFrames.length).toBeGreaterThanOrEqual(1);
		expect(terminalFrames[0].progress).toBe(100);
	});

	test('delivered pending organize progresses are strictly increasing (monotonic delivery)', async ({
		page,
		request,
	}) => {
		const frames = await runMultiFileOrganize(page, request, 'org-progress-mono');
		const pending = frames.filter((f) => f.status === 'pending' && !f.file_path);
		expect(pending.length).toBeGreaterThanOrEqual(1);
		for (let i = 1; i < pending.length; i++)
			expect(pending[i].progress).toBeGreaterThan(pending[i - 1].progress);
	});
});
