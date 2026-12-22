import { describe, expect, it } from 'vitest';
import { makeBatchJob } from '$lib/test-fixtures';
import {
	buildReviewApplyOverrides,
	hydrateReviewApplyControls,
	shouldHydrateReviewApplyControls,
	withCustomReviewMergeStrategy,
	shouldClearUnstartedApplyRecovery,
} from './review-state.svelte';

const makeJob = () =>
	makeBatchJob({
		id: 'job-1',
		total_files: 1,
		completed: 1,
		destination: '/legacy',
		update: true,
		apply_plan: {
			version: 1,
			video_operation: 'leave-in-place',
			nfo_output: 'write',
			media_policy: 'replace',
			merge: {
				scalar_strategy: 'prefer-scraper',
				array_strategy: 'replace',
				source_preset: 'aggressive',
			},
		},
	});

describe('Review apply state', () => {
	it('hydrates once, ignores polling/other-job data, and restores proposed plan on refresh', () => {
		const job = makeJob();
		expect(shouldHydrateReviewApplyControls(null, job, 'job-2')).toBe(false);
		expect(shouldHydrateReviewApplyControls(null, job, 'job-1')).toBe(true);
		const controls = hydrateReviewApplyControls(job);
		controls.skipNfo = true;
		controls.overwriteExistingMedia = false;
		controls.applyScalarStrategy = 'prefer-nfo';
		expect(shouldHydrateReviewApplyControls('job-1', { ...job, progress: 75 }, 'job-1')).toBe(
			false,
		);
		expect(controls.skipNfo).toBe(true);
		expect(hydrateReviewApplyControls(job)).toMatchObject({
			overwriteExistingMedia: true,
			applyScalarStrategy: 'prefer-scraper',
			applyPreset: 'aggressive',
		});
	});

	it('clears preset on custom strategy and builds faithful update/preserve/organize payloads', () => {
		const controls = hydrateReviewApplyControls(makeJob());
		expect(withCustomReviewMergeStrategy(controls, { scalar: 'prefer-nfo' })).toMatchObject({
			applyPreset: undefined,
			applyScalarStrategy: 'prefer-nfo',
			applyArrayStrategy: 'replace',
		});

		const forced = { ...controls, forceOverwrite: true };
		expect(buildReviewApplyOverrides(forced, true, 'metadata-artwork')).toEqual({
			operation_mode: 'metadata-artwork',
			destination: '',
			skip_nfo: false,
			skip_download: false,
			overwrite_existing_media: true,
			preset: 'aggressive',
			scalar_strategy: 'prefer-scraper',
			array_strategy: 'replace',
			force_overwrite: true,
			preserve_nfo: false,
		});

		const preserved = buildReviewApplyOverrides(
			{ ...controls, preserveNfo: true },
			true,
			'metadata-artwork',
		);
		expect(preserved).toMatchObject({
			preserve_nfo: true,
			force_overwrite: false,
			scalar_strategy: 'prefer-scraper',
		});

		const organize = buildReviewApplyOverrides(
			{
				...controls,
				destinationPath: '/output',
				skipDownload: true,
				overwriteExistingMedia: false,
			},
			false,
			'organize',
		);
		expect(organize).toEqual({
			operation_mode: 'organize',
			destination: '/output',
			skip_nfo: false,
			skip_download: true,
			overwrite_existing_media: false,
		});
		expect(organize).not.toHaveProperty('scalar_strategy');
		expect(organize).not.toHaveProperty('force_overwrite');
	});

	it('preserves equal-generation recovery only while a local apply is pending', () => {
		const job = { ...makeJob(), failed: 1, apply_generation: 4 };
		const recovery = { preApplyGeneration: 4, failed: {}, succeeded: [] };
		expect(shouldClearUnstartedApplyRecovery(job, recovery, true)).toBe(false);
		expect(shouldClearUnstartedApplyRecovery(job, recovery, false)).toBe(true);
	});
});
