import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

vi.mock('$lib/utils/desktop', () => ({ isDesktopApp: vi.fn() }));

import { isDesktopApp } from '$lib/utils/desktop';
import { saveJsonFile, saveTextFile, saveYamlFile } from './download';

const mockedIsDesktop = vi.mocked(isDesktopApp);

describe('saveJsonFile', () => {
	const originalFetch = globalThis.fetch;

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

	it('browser: triggers an anchor download and reports saved', async () => {
		mockedIsDesktop.mockReturnValue(false);
		const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});

		const result = await saveJsonFile('word-replacements.json', [
			{ original: 'a', replacement: 'b' },
		]);

		expect(result).toEqual({ saved: true });
		expect(click).toHaveBeenCalledTimes(1);
		expect(URL.createObjectURL).toHaveBeenCalledTimes(1);
		expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:mock');
	});

	it('browser: sets the download filename on the anchor', async () => {
		mockedIsDesktop.mockReturnValue(false);
		vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
			this: HTMLAnchorElement,
		) {
			expect(this.download).toBe('genre-replacements.json');
			expect(this.href).toBe('blob:mock');
		});

		await saveJsonFile('genre-replacements.json', []);
	});

	it('desktop: streams the body to /desktop/save-file and returns the chosen path', async () => {
		mockedIsDesktop.mockReturnValue(true);
		globalThis.fetch = vi.fn(() =>
			Promise.resolve({
				ok: true,
				json: () =>
					Promise.resolve({ saved: true, path: '/Users/test/Downloads/word-replacements.json' }),
			}),
		) as unknown as typeof globalThis.fetch;

		const result = await saveJsonFile('word-replacements.json', [
			{ original: 'a', replacement: 'b' },
		]);

		expect(result).toEqual({ saved: true, path: '/Users/test/Downloads/word-replacements.json' });
		expect(globalThis.fetch).toHaveBeenCalledWith(
			'/desktop/save-file?filename=word-replacements.json',
			expect.objectContaining({
				method: 'POST',
				headers: { 'Content-Type': 'application/octet-stream' },
			}),
		);
		const sentBody = (globalThis.fetch as ReturnType<typeof vi.fn>).mock.calls[0][1].body;
		expect(sentBody).toBe(JSON.stringify([{ original: 'a', replacement: 'b' }], null, 2));
	});

	it('desktop: reports a cancelled native dialog without throwing', async () => {
		mockedIsDesktop.mockReturnValue(true);
		globalThis.fetch = vi.fn(() =>
			Promise.resolve({
				ok: true,
				json: () => Promise.resolve({ saved: false }),
			}),
		) as unknown as typeof globalThis.fetch;

		const result = await saveJsonFile('actresses.json', []);

		expect(result.saved).toBe(false);
		expect(result.path).toBeUndefined();
	});

	it('desktop: surfaces the backend error message', async () => {
		mockedIsDesktop.mockReturnValue(true);
		globalThis.fetch = vi.fn(() =>
			Promise.resolve({
				ok: false,
				status: 500,
				json: () => Promise.resolve({ error: 'desktop: save dialog failed: disk full' }),
			}),
		) as unknown as typeof globalThis.fetch;

		await expect(saveJsonFile('word-replacements.json', [])).rejects.toThrow('disk full');
	});

	it('desktop: falls back to the HTTP status when the error body is not JSON', async () => {
		mockedIsDesktop.mockReturnValue(true);
		globalThis.fetch = vi.fn(() =>
			Promise.resolve({
				ok: false,
				status: 404,
				json: () => Promise.reject(new Error('unexpected content-type')),
			}),
		) as unknown as typeof globalThis.fetch;

		await expect(saveJsonFile('word-replacements.json', [])).rejects.toThrow('HTTP 404');
	});
});

describe('saveTextFile and saveYamlFile', () => {
	const originalFetch = globalThis.fetch;

	beforeEach(() => {
		mockedIsDesktop.mockReset();
		vi.stubGlobal('URL', {
			...URL,
			createObjectURL: vi.fn(() => 'blob:yaml-mock'),
			revokeObjectURL: vi.fn(),
		});
	});

	afterEach(() => {
		globalThis.fetch = originalFetch;
		vi.unstubAllGlobals();
		vi.restoreAllMocks();
	});

	it('saves YAML via Blob with application/x-yaml in browser mode', async () => {
		mockedIsDesktop.mockReturnValue(false);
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
		const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
			this: HTMLAnchorElement,
		) {
			expect(this.download).toBe('anime.yaml');
			expect(this.href).toBe('blob:yaml-mock');
		});

		const result = await saveYamlFile('anime.yaml', 'slug: anime\n');

		expect(result).toEqual({ saved: true });
		expect(click).toHaveBeenCalledTimes(1);
		expect(blobArgs).toEqual([{ parts: ['slug: anime\n'], type: 'application/x-yaml' }]);
	});

	it('streams raw text in desktop mode via saveTextFile', async () => {
		mockedIsDesktop.mockReturnValue(true);
		globalThis.fetch = vi.fn(() =>
			Promise.resolve({
				ok: true,
				json: () => Promise.resolve({ saved: true, path: '/tmp/anime.yaml' }),
			}),
		) as unknown as typeof globalThis.fetch;

		const result = await saveTextFile('anime.yaml', 'slug: anime\n', 'application/x-yaml');

		expect(result).toEqual({ saved: true, path: '/tmp/anime.yaml' });
		expect(globalThis.fetch).toHaveBeenCalledWith(
			'/desktop/save-file?filename=anime.yaml',
			expect.objectContaining({
				method: 'POST',
				body: 'slug: anime\n',
			}),
		);
	});
});
