import { beforeEach, describe, expect, it } from 'vitest';
import type { Config } from '$lib/api/types';
import {
	STORAGE_KEY_INPUT,
	STORAGE_KEY_PROFILE,
	STORAGE_KEY_SCRAPE_STATE,
	isBrowseInPlaceImplied,
	readInitialSelectedProfileId,
	readStoredPath,
	readStoredProfile,
	resolveEffectiveBrowseMode,
	resolveSettingsOperationMode,
	sameSelection,
	saveStoredPath,
	saveStoredProfile,
} from './browse-helpers';

describe('browse-helpers', () => {
	beforeEach(() => {
		localStorage.clear();
		sessionStorage.clear();
	});

	it('reads and writes stored profile and paths safely', () => {
		expect(readStoredProfile()).toBe('');
		saveStoredProfile('prof-1');
		expect(readStoredProfile()).toBe('prof-1');
		saveStoredProfile('');
		expect(localStorage.getItem(STORAGE_KEY_PROFILE)).toBeNull();

		expect(readStoredPath(STORAGE_KEY_INPUT)).toBeNull();
		saveStoredPath(STORAGE_KEY_INPUT, '/media/inbox');
		expect(readStoredPath(STORAGE_KEY_INPUT)).toBe('/media/inbox');
	});

	it('prefers sessionStorage > browseBootstrap > localStorage for initial profile id', () => {
		saveStoredProfile('local-prof');
		expect(readInitialSelectedProfileId(null)).toBe('local-prof');
		expect(readInitialSelectedProfileId({ selectedProfileId: ' boot-prof ' } as never)).toBe(
			'boot-prof',
		);

		sessionStorage.setItem(
			STORAGE_KEY_SCRAPE_STATE,
			JSON.stringify({ selectedProfileId: ' session-prof ' }),
		);
		expect(readInitialSelectedProfileId({ selectedProfileId: 'boot-prof' } as never)).toBe(
			'session-prof',
		);
	});

	it('compares selections independent of order', () => {
		expect(sameSelection(['/a.mp4', '/b.mp4'], ['/b.mp4', '/a.mp4'])).toBe(true);
		expect(sameSelection(['/a.mp4'], ['/a.mp4', '/b.mp4'])).toBe(false);
		expect(sameSelection(['/a.mp4'], ['/c.mp4'])).toBe(false);
	});

	it('resolves operation mode and implied in-place mode', () => {
		const baseConfig = {
			output: { operation_mode: 'in-place', folder_format: '', subfolder_format: [] },
		} as unknown as Config;

		expect(resolveSettingsOperationMode(null)).toBe('organize');
		expect(resolveSettingsOperationMode(baseConfig)).toBe('in-place');

		expect(isBrowseInPlaceImplied('/media', '/media', baseConfig)).toBe(true);
		expect(isBrowseInPlaceImplied('/out', '/media', baseConfig)).toBe(false);
		expect(
			isBrowseInPlaceImplied('/media', '/media', {
				output: { folder_format: '<ID>' },
			} as unknown as Config),
		).toBe(false);

		expect(
			resolveEffectiveBrowseMode({
				isInPlaceImplied: true,
				operationModeOverride: 'organize',
				operationModeOverrideTouched: true,
				config: baseConfig,
			}),
		).toBe('in-place-norenamefolder');

		expect(
			resolveEffectiveBrowseMode({
				isInPlaceImplied: false,
				operationModeOverride: 'preview',
				operationModeOverrideTouched: false,
				config: baseConfig,
			}),
		).toBe('in-place');
	});
});
