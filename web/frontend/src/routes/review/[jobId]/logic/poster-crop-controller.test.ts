import { describe, it, expect, vi, afterEach } from 'vitest';
import { createReviewPosterCropStore } from '../stores/review-poster-crop-store.svelte';
import { BaseClient } from '$lib/api/clients/common';
import type { FileResult, Movie } from '$lib/api/types';
import type { PosterCropBox } from '../review-utils';

interface CallLog {
	calls: string[];
	applyPosterFromUrlAsync: ReturnType<typeof vi.fn>;
	mutatePosterCropAsync: ReturnType<typeof vi.fn>;
}

function makeController(opts: {
	editedPosterUrl?: string;
	serverPosterUrl?: string;
	cropBox?: PosterCropBox | null;
	maxPosterHeight?: number | null;
	persistRejects?: boolean;
	prepareCropAsset?: (
		sourceURL: string,
	) => Promise<{ displayURL: string; identity: { revision: number; fingerprint: string } }>;
	getCropAssetIdentity?: () => Promise<{ revision: number; fingerprint: string } | null>;
	now?: () => number;
}): { controller: ReturnType<typeof createReviewPosterCropStore>; log: CallLog } {
	const movie: Movie = {
		id: 'STARS-136',
		title: 'Test Movie',
		poster_url: opts.editedPosterUrl ?? 'https://dmm/jacket-full.jpg',
	};
	const result: FileResult = {
		result_id: 'res-1',
		file_path: '/tmp/test-video.mp4',
		movie_id: 'STARS-136',
		status: 'completed',
		started_at: '',
		is_multi_part: false,
		part_number: 0,
		part_suffix: '',
		movie: {
			id: 'STARS-136',
			title: 'Test Movie',
			poster_url: opts.serverPosterUrl ?? 'https://dmm/digital-poster.jpg',
		},
	};

	const calls: string[] = [];
	const applyPosterFromUrlAsync = vi.fn(async (_resultId: string, _url: string) => {
		calls.push('persist');
		if (opts.persistRejects) throw new Error('download failed');
	});
	const mutatePosterCropAsync = vi.fn(
		async (_jobId: string, _resultId: string, _crop: PosterCropBox, _max?: number) => {
			calls.push('crop');
		},
	);

	const controller = createReviewPosterCropStore({
		getBrowser: () => true,
		getJobId: () => 'job-1',
		getCurrentMovie: () => movie,
		getCurrentResult: () => result,
		getCropAssetIdentity: opts.getCropAssetIdentity,
		prepareCropAsset: opts.prepareCropAsset,
		applyPosterFromUrlAsync,
		mutatePosterCropAsync,
		now: opts.now,
	});
	controller.showPosterCropModal = true;
	controller.cropBox =
		opts.cropBox === undefined ? { x: 0, y: 0, width: 100, height: 200 } : opts.cropBox;
	controller.maxPosterHeight = opts.maxPosterHeight === undefined ? null : opts.maxPosterHeight;

	return {
		controller,
		log: { calls, applyPosterFromUrlAsync, mutatePosterCropAsync },
	};
}

describe('applyPosterCrop — persisted identity binding', () => {
	it('uses the identity captured from the displayed asset instead of probing on Apply', async () => {
		const identity = { revision: 7, fingerprint: 'a'.repeat(64) };
		const prepareCropAsset = vi.fn(async (_sourceURL: string) => ({
			displayURL: 'blob:poster',
			identity,
		}));
		const getCropAssetIdentity = vi.fn(async () => {
			throw new Error('submission-time probe must not run');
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
	});

	it('surfaces a submission-time identity probe failure', async () => {
		const setIdentity = vi.fn(async () => {
			throw new Error('network down');
		});
		const { controller, log } = makeController({
			editedPosterUrl: 'https://dmm/poster.jpg',
			serverPosterUrl: 'https://dmm/poster.jpg',
			getCropAssetIdentity: setIdentity,
		});

		await controller.applyPosterCrop();

		expect(controller.posterCropLoadError).toBe(
			'Unable to verify the installed poster source. Reopen the crop and try again.',
		);
		expect(log.mutatePosterCropAsync).not.toHaveBeenCalled();
	});
});

describe('applyPosterCrop — persist edited URL before cropping (issue #37)', () => {
	it('persists the edited poster URL before applying the crop when URL differs from server', async () => {
		const { controller, log } = makeController({
			editedPosterUrl: 'https://dmm/jacket-full.jpg',
			serverPosterUrl: 'https://dmm/digital-poster.jpg',
		});

		await controller.applyPosterCrop();

		expect(log.applyPosterFromUrlAsync).toHaveBeenCalledWith(
			'res-1',
			'https://dmm/jacket-full.jpg',
		);
		expect(log.mutatePosterCropAsync).toHaveBeenCalledTimes(1);
		expect(log.calls).toEqual(['persist', 'crop']);
		expect(controller.cropApplying).toBe(false);
	});

	it('does not persist when the poster URL matches the server (no client-side edit)', async () => {
		const sameUrl = 'https://dmm/digital-poster.jpg';
		const { controller, log } = makeController({
			editedPosterUrl: sameUrl,
			serverPosterUrl: sameUrl,
		});

		await controller.applyPosterCrop();

		expect(log.applyPosterFromUrlAsync).not.toHaveBeenCalled();
		expect(log.mutatePosterCropAsync).toHaveBeenCalledTimes(1);
		expect(log.calls).toEqual(['crop']);
		expect(controller.cropApplying).toBe(false);
	});

	it('aborts the crop if persisting the URL fails, but still clears cropApplying', async () => {
		const { controller, log } = makeController({
			editedPosterUrl: 'https://dmm/jacket-full.jpg',
			serverPosterUrl: 'https://dmm/digital-poster.jpg',
			persistRejects: true,
		});

		await controller.applyPosterCrop();

		expect(log.applyPosterFromUrlAsync).toHaveBeenCalledTimes(1);
		expect(log.mutatePosterCropAsync).not.toHaveBeenCalled();
		expect(controller.cropApplying).toBe(false);
		expect(log.calls).not.toContain('crop');
	});

	it('passes maxPosterHeight through to the crop mutation', async () => {
		const sameUrl = 'https://dmm/poster.jpg';
		const { controller, log } = makeController({
			editedPosterUrl: sameUrl,
			serverPosterUrl: sameUrl,
			maxPosterHeight: 1200,
		});

		await controller.applyPosterCrop();

		expect(log.mutatePosterCropAsync).toHaveBeenCalledWith(
			'job-1',
			'res-1',
			expect.any(Object),
			1200,
		);
	});

	it('does nothing when there is no crop box', async () => {
		const { controller, log } = makeController({
			editedPosterUrl: 'https://dmm/jacket-full.jpg',
			serverPosterUrl: 'https://dmm/digital-poster.jpg',
			cropBox: null,
		});

		await controller.applyPosterCrop();

		expect(log.applyPosterFromUrlAsync).not.toHaveBeenCalled();
		expect(log.mutatePosterCropAsync).not.toHaveBeenCalled();
		expect(controller.cropApplying).toBe(false);
	});
});

describe('openPosterCropModal — prepared legacy fallback', () => {
	it('retries the legacy poster when the prepared full-size asset is absent', async () => {
		let attempt = 0;
		const identity = { revision: 3, fingerprint: 'b'.repeat(64) };
		const prepareCropAsset = vi.fn(async (_sourceURL: string) => {
			attempt += 1;
			if (attempt === 1) throw new Error('full-size poster is absent');
			return { displayURL: 'blob:legacy-poster', identity };
		});
		const { controller } = makeController({
			editedPosterUrl: 'https://dmm/poster.jpg',
			serverPosterUrl: 'https://dmm/poster.jpg',
			prepareCropAsset,
			now: () => 12345,
		});

		controller.openPosterCropModal();
		await new Promise<void>((resolve) => setTimeout(resolve, 0));
		await new Promise<void>((resolve) => setTimeout(resolve, 0));

		expect(prepareCropAsset).toHaveBeenCalledTimes(2);
		expect(prepareCropAsset.mock.calls[0][0]).toContain('/STARS-136-full.jpg');
		expect(prepareCropAsset.mock.calls[1][0]).toContain('/STARS-136.jpg');
		expect(prepareCropAsset.mock.calls[1][0]).toContain('v=12345');
		expect(controller.posterCropLoadError).toBeNull();
	});
});

describe('openPosterCropModal — crop source URL formation (poster rendering regressions)', () => {
	afterEach(() => {
		BaseClient.setSessionID(null);
	});

	function makeCropController() {
		BaseClient.setSessionID('sid-abc');
		const movie: Movie = {
			id: 'GOOD-001',
			title: 'Test Movie',
			poster_url: 'https://dmm/poster-GOOD-001.jpg',
		};
		const result: FileResult = {
			result_id: 'res-1',
			file_path: '/tmp/GOOD-001.mp4',
			movie_id: 'GOOD-001',
			status: 'completed',
			started_at: '',
			is_multi_part: false,
			part_number: 0,
			part_suffix: '',
			movie: { id: 'GOOD-001', title: 'Test Movie', poster_url: 'https://dmm/poster-GOOD-001.jpg' },
		};
		return createReviewPosterCropStore({
			getBrowser: () => true,
			getJobId: () => 'job-1',
			getCurrentMovie: () => movie,
			getCurrentResult: () => result,
			applyPosterFromUrlAsync: vi.fn(async () => {}),
			mutatePosterCropAsync: vi.fn(async () => {}),
			now: () => 12345,
		});
	}

	it('builds the crop source URL with at most one ? separator and includes the session param (no duplicated ? corrupting the query string)', () => {
		const controller = makeCropController();
		controller.openPosterCropModal();

		const url = controller.cropSourceURL;
		expect(url, 'crop source URL must be populated').toBeTruthy();
		expect(url, 'crop source URL must include the session param').toContain('session=sid-abc');
		expect(
			(url.match(/\?/g) ?? []).length,
			`crop source URL must have at most one "?", got: ${url}`,
		).toBeLessThanOrEqual(1);
	});

	it('uses the correct separator when appending the cache-busting v= param to a session-tagged URL', () => {
		const controller = makeCropController();
		controller.openPosterCropModal();

		const url = controller.cropSourceURL;
		expect(url, 'crop source URL must include the session param').toContain('session=sid-abc');
		expect(url, 'crop source URL must include the cache-busting v= param').toContain('v=12345');
		expect(url, 'session + v params must be joined with &, not a duplicated ?').toMatch(
			/[?&]v=12345/,
		);
	});
});

describe('openPosterCropModal — canonical movie ID wins over stale result FK (issue: 300MIUM-1360)', () => {
	afterEach(() => {
		BaseClient.setSessionID(null);
	});

	it('builds the crop source URL from the canonical movie.id, not the stale result.movie_id FK', () => {
		BaseClient.setSessionID('sid-abc');
		const movie: Movie = {
			id: '300MIUM-1360',
			title: 'Test Movie',
			poster_url: 'https://dmm/poster.jpg',
		};
		const result: FileResult = {
			result_id: 'res-1',
			file_path: '/tmp/300MIUM-1360.mp4',
			movie_id: 'MIUM-1360',
			status: 'completed',
			started_at: '',
			is_multi_part: false,
			part_number: 0,
			part_suffix: '',
			movie: { id: '300MIUM-1360', title: 'Test Movie', poster_url: 'https://dmm/poster.jpg' },
		};
		const controller = createReviewPosterCropStore({
			getBrowser: () => true,
			getJobId: () => 'job-1',
			getCurrentMovie: () => movie,
			getCurrentResult: () => result,
			applyPosterFromUrlAsync: vi.fn(async () => {}),
			mutatePosterCropAsync: vi.fn(async () => {}),
			now: () => 12345,
		});
		controller.openPosterCropModal();

		const url = controller.cropSourceURL;
		expect(
			url,
			'crop source URL must use the canonical movie.id (300MIUM-1360-full.jpg)',
		).toContain('/api/v1/temp/posters/job-1/300MIUM-1360-full.jpg');
		expect(url, 'crop source URL must NOT use the stale result.movie_id filename').not.toContain(
			'/MIUM-1360-full.jpg',
		);
		expect(url, 'crop source URL must NOT use the stale result.movie_id filename').not.toContain(
			'/MIUM-1360.jpg',
		);
	});
});

describe('openPosterCropModal — persisted movie ID wins over unsaved edit overlay (Codex review)', () => {
	afterEach(() => {
		BaseClient.setSessionID(null);
	});

	it('builds the crop source URL from the persisted result.movie.id, not the unsaved currentMovie.id edit', () => {
		BaseClient.setSessionID('sid-abc');
		const movie: Movie = {
			id: 'EDITED-001',
			title: 'Test Movie',
			poster_url: 'https://dmm/poster.jpg',
		};
		const result: FileResult = {
			result_id: 'res-1',
			file_path: '/tmp/300MIUM-1360.mp4',
			movie_id: 'MIUM-1360',
			status: 'completed',
			started_at: '',
			is_multi_part: false,
			part_number: 0,
			part_suffix: '',
			movie: { id: '300MIUM-1360', title: 'Test Movie', poster_url: 'https://dmm/poster.jpg' },
		};
		const controller = createReviewPosterCropStore({
			getBrowser: () => true,
			getJobId: () => 'job-1',
			getCurrentMovie: () => movie,
			getCurrentResult: () => result,
			applyPosterFromUrlAsync: vi.fn(async () => {}),
			mutatePosterCropAsync: vi.fn(async () => {}),
			now: () => 12345,
		});
		controller.openPosterCropModal();

		const url = controller.cropSourceURL;
		expect(
			url,
			'crop source URL must use the persisted result.movie.id (300MIUM-1360-full.jpg)',
		).toContain('/api/v1/temp/posters/job-1/300MIUM-1360-full.jpg');
		expect(
			url,
			'crop source URL must NOT use the unsaved currentMovie.id (EDITED-001-full.jpg)',
		).not.toContain('/EDITED-001');
	});

	it('resetForJob releases prepared crop assets and discards late in-flight preparations (P2-87)', async () => {
		let resolvePrepare!: (v: {
			displayURL: string;
			identity: { revision: number; fingerprint: string };
		}) => void;
		const releaseCropAsset = vi.fn();
		const movie: Movie = { id: 'ABC-123', title: 'Test', poster_url: 'https://dmm/p.jpg' };
		const result: FileResult = {
			result_id: 'res-1',
			file_path: '/tmp/ABC-123.mp4',
			movie_id: 'ABC-123',
			status: 'completed',
			started_at: '',
			is_multi_part: false,
			part_number: 0,
			part_suffix: '',
			movie,
		};
		const controller = createReviewPosterCropStore({
			getBrowser: () => true,
			getJobId: () => 'job-a',
			getCurrentMovie: () => movie,
			getCurrentResult: () => result,
			prepareCropAsset: () =>
				new Promise((resolve) => {
					resolvePrepare = resolve;
				}),
			releaseCropAsset,
			applyPosterFromUrlAsync: vi.fn(async () => {}),
			mutatePosterCropAsync: vi.fn(async () => {}),
		});

		controller.openPosterCropModal();
		controller.resetForJob();
		resolvePrepare({
			displayURL: 'blob:stale-job-a',
			identity: { revision: 1, fingerprint: 'fp-a' },
		});
		await Promise.resolve();
		await Promise.resolve();

		expect(releaseCropAsset).toHaveBeenCalledWith('blob:stale-job-a');
		expect(controller.cropSourceURL).toBe('');
	});
});
