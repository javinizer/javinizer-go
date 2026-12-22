import { describe, it, expect, vi, afterEach } from 'vitest';
import { createReviewPosterCropStore } from '../stores/review-poster-crop-store.svelte';
import { BaseClient } from '$lib/api/clients/common';
import type { PosterCropBox } from '../review-utils';
import { deferred, makeFileResult, makeMovie } from '$lib/test-fixtures';

function makeController(
	opts: {
		jobId?: string;
		movieId?: string;
		resultMovieId?: string;
		serverMovieId?: string;
		editedPosterUrl?: string;
		serverPosterUrl?: string;
		cropBox?: PosterCropBox | null;
		maxPosterHeight?: number | null;
		persistRejects?: boolean;
		prepareCropAsset?: (
			url: string,
		) => Promise<{ displayURL: string; identity: { revision: number; fingerprint: string } }>;
		releaseCropAsset?: (url: string) => void;
		getCropAssetIdentity?: () => Promise<{ revision: number; fingerprint: string } | null>;
		now?: () => number;
	} = {},
) {
	const movieId = opts.movieId ?? 'STARS-136';
	const serverMovieId = opts.serverMovieId ?? movieId;
	const posterUrl = opts.serverPosterUrl ?? 'https://dmm/digital-poster.jpg';
	const movie = makeMovie({ id: movieId, poster_url: opts.editedPosterUrl ?? posterUrl });
	const result = makeFileResult({
		result_id: 'res-1',
		file_path: `/tmp/${serverMovieId}.mp4`,
		movie_id: opts.resultMovieId ?? serverMovieId,
		movie: makeMovie({ id: serverMovieId, poster_url: posterUrl }),
	});
	const calls: string[] = [];
	const applyPosterFromUrlAsync = vi.fn(async () => {
		calls.push('persist');
		if (opts.persistRejects) throw new Error('download failed');
	});
	const mutatePosterCropAsync = vi.fn(async () => {
		calls.push('crop');
	});

	const controller = createReviewPosterCropStore({
		getBrowser: () => true,
		getJobId: () => opts.jobId ?? 'job-1',
		getCurrentMovie: () => movie,
		getCurrentResult: () => result,
		getCropAssetIdentity: opts.getCropAssetIdentity,
		prepareCropAsset: opts.prepareCropAsset,
		releaseCropAsset: opts.releaseCropAsset,
		applyPosterFromUrlAsync,
		mutatePosterCropAsync,
		now: opts.now,
	});
	controller.showPosterCropModal = true;
	controller.cropBox =
		opts.cropBox === undefined ? { x: 0, y: 0, width: 100, height: 200 } : opts.cropBox;
	controller.maxPosterHeight = opts.maxPosterHeight === undefined ? null : opts.maxPosterHeight;
	return { controller, log: { calls, applyPosterFromUrlAsync, mutatePosterCropAsync } };
}

describe('poster-crop-controller', () => {
	afterEach(() => BaseClient.setSessionID(null));

	it('uses prepared identity instead of submission-time probe and surfaces probe errors', async () => {
		const identity = { revision: 7, fingerprint: 'a'.repeat(64) };
		const prepareCropAsset = vi.fn(async () => ({ displayURL: 'blob:poster', identity }));
		const getCropAssetIdentity = vi.fn(async () => {
			throw new Error('must not run');
		});
		const { controller, log } = makeController({
			editedPosterUrl: 'https://dmm/poster.jpg',
			serverPosterUrl: 'https://dmm/poster.jpg',
			prepareCropAsset,
			getCropAssetIdentity,
		});
		controller.openPosterCropModal();
		await Promise.resolve();
		await Promise.resolve();
		controller.cropBox = { x: 0, y: 0, width: 100, height: 200 };
		await controller.applyPosterCrop();
		expect(prepareCropAsset).toHaveBeenCalled();
		expect(getCropAssetIdentity).not.toHaveBeenCalled();
		expect(log.mutatePosterCropAsync).toHaveBeenCalledWith(
			'job-1',
			'res-1',
			expect.any(Object),
			undefined,
			identity,
		);

		const failing = makeController({
			editedPosterUrl: 'https://dmm/poster.jpg',
			serverPosterUrl: 'https://dmm/poster.jpg',
			getCropAssetIdentity: vi.fn(async () => {
				throw new Error('network down');
			}),
		});
		await failing.controller.applyPosterCrop();
		expect(failing.controller.posterCropLoadError).toBe(
			'Unable to verify the installed poster source. Reopen the crop and try again.',
		);
		expect(failing.log.mutatePosterCropAsync).not.toHaveBeenCalled();
	});

	it.each([
		{
			name: 'persists edited URL before cropping',
			edited: 'https://dmm/jacket-full.jpg',
			server: 'https://dmm/digital-poster.jpg',
			wantCalls: ['persist', 'crop'],
		},
		{
			name: 'skips persist when URL unchanged',
			edited: 'https://dmm/digital-poster.jpg',
			server: 'https://dmm/digital-poster.jpg',
			wantCalls: ['crop'],
		},
		{
			name: 'aborts crop when persist fails',
			edited: 'https://dmm/jacket-full.jpg',
			server: 'https://dmm/digital-poster.jpg',
			persistRejects: true,
			wantCalls: ['persist'],
		},
		{
			name: 'no-ops without cropBox',
			edited: 'https://dmm/jacket-full.jpg',
			server: 'https://dmm/digital-poster.jpg',
			cropBox: null,
			wantCalls: [] as string[],
		},
	])('applyPosterCrop: $name', async ({ edited, server, persistRejects, cropBox, wantCalls }) => {
		const { controller, log } = makeController({
			editedPosterUrl: edited,
			serverPosterUrl: server,
			persistRejects,
			cropBox,
			maxPosterHeight: 1200,
		});
		await controller.applyPosterCrop();
		expect(log.calls).toEqual(wantCalls);
		expect(controller.cropApplying).toBe(false);
		if (wantCalls.includes('crop')) {
			expect(log.mutatePosterCropAsync).toHaveBeenCalledWith(
				'job-1',
				'res-1',
				expect.any(Object),
				1200,
			);
		}
	});

	it('retries legacy poster on prepared full-size absence and releases stale preparations on resetForJob', async () => {
		let attempt = 0;
		const prepareCropAsset = vi.fn(async (_url: string) => {
			attempt += 1;
			if (attempt === 1) throw new Error('full-size poster is absent');
			return {
				displayURL: 'blob:legacy-poster',
				identity: { revision: 3, fingerprint: 'b'.repeat(64) },
			};
		});
		const { controller } = makeController({
			editedPosterUrl: 'https://dmm/poster.jpg',
			serverPosterUrl: 'https://dmm/poster.jpg',
			prepareCropAsset,
			now: () => 12345,
		});
		controller.openPosterCropModal();
		await new Promise<void>((r) => setTimeout(r, 0));
		await new Promise<void>((r) => setTimeout(r, 0));
		expect(prepareCropAsset).toHaveBeenCalledTimes(2);
		expect(prepareCropAsset.mock.calls[0][0]).toContain('/STARS-136-full.jpg');
		expect(prepareCropAsset.mock.calls[1][0]).toContain('/STARS-136.jpg');
		expect(prepareCropAsset.mock.calls[1][0]).toContain('v=12345');
		expect(controller.posterCropLoadError).toBeNull();

		const pending = deferred<{
			displayURL: string;
			identity: { revision: number; fingerprint: string };
		}>();
		const releaseCropAsset = vi.fn();
		const resetCtrl = makeController({
			jobId: 'job-a',
			movieId: 'ABC-123',
			prepareCropAsset: () => pending.promise,
			releaseCropAsset,
		}).controller;
		resetCtrl.openPosterCropModal();
		resetCtrl.resetForJob();
		pending.resolve({
			displayURL: 'blob:stale-job-a',
			identity: { revision: 1, fingerprint: 'fp-a' },
		});
		await Promise.resolve();
		await Promise.resolve();
		expect(releaseCropAsset).toHaveBeenCalledWith('blob:stale-job-a');
		expect(resetCtrl.cropSourceURL).toBe('');
	});

	it('builds cropSourceURL with single ?, session & v params, and persisted movie.id precedence', () => {
		BaseClient.setSessionID('sid-abc');
		const c1 = makeController({ movieId: 'GOOD-001', now: () => 12345 }).controller;
		c1.openPosterCropModal();
		expect(c1.cropSourceURL).toContain('session=sid-abc');
		expect(c1.cropSourceURL).toMatch(/[?&]v=12345/);
		expect((c1.cropSourceURL.match(/\?/g) ?? []).length).toBeLessThanOrEqual(1);

		const c2 = makeController({
			movieId: '300MIUM-1360',
			resultMovieId: 'MIUM-1360',
			serverMovieId: '300MIUM-1360',
			now: () => 12345,
		}).controller;
		c2.openPosterCropModal();
		expect(c2.cropSourceURL).toContain('/api/v1/temp/posters/job-1/300MIUM-1360-full.jpg');
		expect(c2.cropSourceURL).not.toContain('/MIUM-1360');

		const c3 = makeController({
			movieId: 'EDITED-001',
			resultMovieId: 'MIUM-1360',
			serverMovieId: '300MIUM-1360',
			now: () => 12345,
		}).controller;
		c3.openPosterCropModal();
		expect(c3.cropSourceURL).toContain('/api/v1/temp/posters/job-1/300MIUM-1360-full.jpg');
		expect(c3.cropSourceURL).not.toContain('/EDITED-001');
	});
});
