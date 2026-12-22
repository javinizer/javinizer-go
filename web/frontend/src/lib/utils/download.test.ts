import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

vi.mock('$lib/utils/desktop', () => ({ isDesktopApp: vi.fn() }));

import { isDesktopApp } from '$lib/utils/desktop';
import { saveJsonFile, saveTextFile, saveYamlFile } from './download';

const mockedIsDesktop = vi.mocked(isDesktopApp);

describe('download helpers', () => {
	const originalFetch = globalThis.fetch;
	const mockFetch = (ok: boolean, body: () => Promise<unknown>, status = ok ? 200 : 500) => {
		globalThis.fetch = vi.fn(() =>
			Promise.resolve({ ok, status, json: body }),
		) as unknown as typeof fetch;
	};

	beforeEach(() => {
		mockedIsDesktop.mockReset();
		vi.stubGlobal('URL', {
			...URL,
			createObjectURL: vi.fn(() => 'blob:mock'),
			revokeObjectURL: vi.fn(),
		});
	});
	afterEach(() => {
		globalThis.fetch = originalFetch;
		vi.unstubAllGlobals();
		vi.restoreAllMocks();
	});

	it('browser: triggers anchor download with filename and MIME type', async () => {
		mockedIsDesktop.mockReturnValue(false);
		const seen: Array<{ download: string; href: string }> = [];
		const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
			this: HTMLAnchorElement,
		) {
			seen.push({ download: this.download, href: this.href });
		});

		expect(
			await saveJsonFile('word-replacements.json', [{ original: 'a', replacement: 'b' }]),
		).toEqual({
			saved: true,
		});
		expect(click).toHaveBeenCalledTimes(1);
		expect(URL.createObjectURL).toHaveBeenCalledTimes(1);
		expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:mock');
		await saveJsonFile('genre-replacements.json', []);
		expect(seen).toEqual([
			{ download: 'word-replacements.json', href: 'blob:mock' },
			{ download: 'genre-replacements.json', href: 'blob:mock' },
		]);

		const blobArgs: { parts: BlobPart[]; type?: string }[] = [];
		const OriginalBlob = globalThis.Blob;
		vi.stubGlobal(
			'Blob',
			class extends OriginalBlob {
				constructor(parts: BlobPart[], options?: BlobPropertyBag) {
					super(parts, options);
					blobArgs.push({ parts, type: options?.type });
				}
			},
		);
		expect(await saveYamlFile('anime.yaml', 'slug: anime\n')).toEqual({ saved: true });
		expect(seen.at(-1)).toEqual({ download: 'anime.yaml', href: 'blob:mock' });
		expect(blobArgs).toEqual([{ parts: ['slug: anime\n'], type: 'application/x-yaml' }]);
	});

	it('desktop: streams JSON and raw text to /desktop/save-file and handles cancel', async () => {
		mockedIsDesktop.mockReturnValue(true);
		const payload = [{ original: 'a', replacement: 'b' }];
		mockFetch(true, async () => ({
			saved: true,
			path: '/Users/test/Downloads/word-replacements.json',
		}));
		expect(await saveJsonFile('word-replacements.json', payload)).toEqual({
			saved: true,
			path: '/Users/test/Downloads/word-replacements.json',
		});
		expect(globalThis.fetch).toHaveBeenCalledWith(
			'/desktop/save-file?filename=word-replacements.json',
			expect.objectContaining({
				method: 'POST',
				headers: { 'Content-Type': 'application/octet-stream' },
				body: JSON.stringify(payload, null, 2),
			}),
		);

		mockFetch(true, async () => ({ saved: false }));
		const cancelled = await saveJsonFile('actresses.json', []);
		expect([cancelled.saved, cancelled.path]).toEqual([false, undefined]);

		mockFetch(true, async () => ({ saved: true, path: '/tmp/anime.yaml' }));
		expect(await saveTextFile('anime.yaml', 'slug: anime\n', 'application/x-yaml')).toEqual({
			saved: true,
			path: '/tmp/anime.yaml',
		});
		expect(globalThis.fetch).toHaveBeenCalledWith(
			'/desktop/save-file?filename=anime.yaml',
			expect.objectContaining({ method: 'POST', body: 'slug: anime\n' }),
		);
	});

	it.each([
		[
			'backend error message',
			500,
			async () => ({ error: 'desktop: save dialog failed: disk full' }),
			'disk full',
		],
		[
			'HTTP status fallback',
			404,
			async () => Promise.reject(new Error('unexpected content-type')),
			'HTTP 404',
		],
	])('desktop: surfaces %s', async (_name, status, body, want) => {
		mockedIsDesktop.mockReturnValue(true);
		mockFetch(false, body, status);
		await expect(saveJsonFile('word-replacements.json', [])).rejects.toThrow(want);
	});
});
