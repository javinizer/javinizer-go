import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$app/environment', () => ({ browser: true }));

import { jsonResponse, textResponse } from '../../../../test/harness/fetch';
import { apiClient } from '../client';
import { ApiError, BaseClient } from './common';
import { JobClient, ScraperClient } from './jobs';
import { ProfileClient } from './profiles';

describe('ProfileClient', () => {
	const client = new ProfileClient('http://api.test');
	let fetchMock: ReturnType<typeof vi.fn>;

	beforeEach(() => {
		fetchMock = vi.fn();
		vi.stubGlobal('fetch', fetchMock);
		BaseClient.setSessionID(null);
	});
	afterEach(() => {
		vi.unstubAllGlobals();
		vi.restoreAllMocks();
		BaseClient.setSessionID(null);
	});

	it('handles CRUD endpoints, encoding, effective query, and YAML export/import', async () => {
		const listPayload = { profiles: [{ id: 'p1', slug: 'anime', name: 'Anime' }], total: 1 };
		fetchMock.mockResolvedValueOnce(jsonResponse(listPayload));
		expect(await client.listProfiles()).toEqual(listPayload);
		expect(fetchMock).toHaveBeenLastCalledWith(
			'http://api.test/api/v1/profiles',
			expect.objectContaining({ credentials: 'same-origin' }),
		);

		fetchMock.mockResolvedValue(jsonResponse({ id: 'p/1', slug: 'anime' }));
		await client.getProfile('p/1');
		expect(fetchMock.mock.calls.at(-1)![0]).toBe('http://api.test/api/v1/profiles/p%2F1');
		await client.getProfile('anime-4k', true);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(
			'http://api.test/api/v1/profiles/anime-4k?effective=true',
		);

		const createReq = {
			name: 'Anime 4K',
			clone_from: 'base-slug',
			overrides: { output: { folder_format: '<ID>' } },
		};
		fetchMock.mockResolvedValueOnce(jsonResponse({ id: 'p2', ...createReq }, 201));
		expect((await client.createProfile(createReq)).id).toBe('p2');
		expect(fetchMock.mock.calls.at(-1)![1]).toMatchObject({
			method: 'POST',
			body: JSON.stringify(createReq),
		});

		const updateReq = {
			name: 'Anime Updated',
			slug: 'anime-updated',
			description: 'desc',
			source_dir: '/in',
			destination_dir: '/out',
			default_apply_plan: null,
			selected_scrapers: ['dmm'],
			overrides: { file_matching: { min_size_mb: 50 } },
		};
		fetchMock.mockResolvedValueOnce(jsonResponse({ id: 'p1', ...updateReq }));
		expect((await client.updateProfile('p1', updateReq)).slug).toBe('anime-updated');
		expect(fetchMock.mock.calls.at(-1)).toEqual([
			'http://api.test/api/v1/profiles/p1',
			expect.objectContaining({ method: 'PUT', body: JSON.stringify(updateReq) }),
		]);

		fetchMock.mockResolvedValueOnce(textResponse('{"message":"Profile deleted successfully"}'));
		await expect(client.deleteProfile('p1')).resolves.toBeUndefined();
		expect(fetchMock.mock.calls.at(-1)).toEqual([
			'http://api.test/api/v1/profiles/p1',
			expect.objectContaining({ method: 'DELETE' }),
		]);

		const yaml = 'slug: anime\nname: Anime\n';
		fetchMock.mockResolvedValueOnce(textResponse(yaml));
		expect(await client.exportProfile('anime')).toBe(yaml);
		expect(fetchMock.mock.calls.at(-1)).toEqual([
			'http://api.test/api/v1/profiles/anime/export',
			expect.objectContaining({ credentials: 'same-origin' }),
		]);

		fetchMock.mockResolvedValue(jsonResponse({ id: 'p3', slug: 'imported' }, 201));
		for (const input of [{ yaml }, yaml]) {
			await client.importProfile(input);
			expect(fetchMock.mock.calls.at(-1)).toEqual([
				'http://api.test/api/v1/profiles/import',
				expect.objectContaining({ method: 'POST', body: JSON.stringify({ yaml }) }),
			]);
		}
	});

	it('propagates structured ApiError on failed exportProfile', async () => {
		fetchMock.mockResolvedValue(jsonResponse({ error: 'profile not found' }, 404, 'Not Found'));
		await expect(client.exportProfile('missing')).rejects.toMatchObject({
			name: 'ApiError',
			message: 'profile not found',
			status: 404,
		});
		await expect(client.exportProfile('missing')).rejects.toBeInstanceOf(ApiError);
	});
});

describe('JobClient & ScraperClient profile integration', () => {
	const jobClient = new JobClient('http://api.test');
	const scraperClient = new ScraperClient('http://api.test');
	let fetchMock: ReturnType<typeof vi.fn>;

	beforeEach(() => {
		fetchMock = vi.fn();
		vi.stubGlobal('fetch', fetchMock);
	});
	afterEach(() => {
		vi.unstubAllGlobals();
		vi.restoreAllMocks();
	});

	it('swaps job profile via PATCH /api/v1/batch/:id/profile', async () => {
		const resp = {
			job_id: 'job/1',
			profile_id: 'prof-2',
			profile_name: 'Anime',
			destination_dir: '/out/anime',
		};
		fetchMock.mockResolvedValue(jsonResponse(resp));
		await expect(jobClient.updateBatchJobProfile('job/1', 'prof-2')).resolves.toEqual(resp);
		expect(fetchMock).toHaveBeenCalledWith(
			'http://api.test/api/v1/batch/job%2F1/profile',
			expect.objectContaining({ method: 'PATCH', body: JSON.stringify({ profile_id: 'prof-2' }) }),
		);
		await jobClient.updateBatchJobProfile('job-1', null);
		expect(fetchMock.mock.calls[1][1]).toMatchObject({
			method: 'PATCH',
			body: JSON.stringify({ profile_id: '' }),
		});
	});

	it('sends ?profile_id= only when non-empty in scraper endpoints', async () => {
		fetchMock.mockResolvedValue(
			jsonResponse({ scrapers: [{ name: 'dmm', display_title: 'DMM', enabled: true }] }),
		);
		const cases: [string | null | undefined, string][] = [
			[undefined, ''],
			['', ''],
			[null, ''],
			['anime 4k', '?profile_id=anime+4k'],
		];
		for (const [id, qs] of cases) {
			await scraperClient.getAvailableScrapers(id);
			expect(fetchMock.mock.calls.at(-1)![0]).toBe(`http://api.test/api/v1/scrapers${qs}`);
		}
		expect(await scraperClient.getScrapers('prof-1')).toEqual([
			{ name: 'dmm', display_title: 'DMM', enabled: true, options: {} },
		]);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(
			'http://api.test/api/v1/scrapers?profile_id=prof-1',
		);
	});

	it('wires profile and job-profile facade methods on apiClient', async () => {
		const spies = {
			list: vi
				.spyOn(apiClient.profiles, 'listProfiles')
				.mockResolvedValue({ profiles: [], total: 0 }),
			get: vi.spyOn(apiClient.profiles, 'getProfile').mockResolvedValue({} as never),
			create: vi.spyOn(apiClient.profiles, 'createProfile').mockResolvedValue({} as never),
			update: vi.spyOn(apiClient.profiles, 'updateProfile').mockResolvedValue({} as never),
			del: vi.spyOn(apiClient.profiles, 'deleteProfile').mockResolvedValue(),
			exp: vi.spyOn(apiClient.profiles, 'exportProfile').mockResolvedValue('slug: a'),
			imp: vi.spyOn(apiClient.profiles, 'importProfile').mockResolvedValue({} as never),
			swap: vi.spyOn(apiClient.jobs, 'updateBatchJobProfile').mockResolvedValue({} as never),
			avail: vi
				.spyOn(apiClient.scrapers, 'getAvailableScrapers')
				.mockResolvedValue({ scrapers: [] }),
			scrapers: vi.spyOn(apiClient.scrapers, 'getScrapers').mockResolvedValue([]),
		};
		await apiClient.listProfiles();
		await apiClient.getProfile('p1', true);
		await apiClient.createProfile({ name: 'A' });
		await apiClient.updateProfile('p1', {
			name: 'A',
			slug: 'a',
			description: '',
			source_dir: '',
			destination_dir: '',
			selected_scrapers: [],
			overrides: {},
		});
		await apiClient.deleteProfile('p1');
		await apiClient.exportProfile('p1');
		await apiClient.importProfile({ yaml: 'name: A' });
		await apiClient.updateBatchJobProfile('j1', 'p1');
		await apiClient.getAvailableScrapers('p1');
		await apiClient.getScrapers('p1');
		expect(spies.list).toHaveBeenCalledOnce();
		expect(spies.get).toHaveBeenCalledWith('p1', true, undefined);
		expect(spies.create).toHaveBeenCalledWith({ name: 'A' });
		expect(spies.update).toHaveBeenCalledOnce();
		expect(spies.del).toHaveBeenCalledWith('p1');
		expect(spies.exp).toHaveBeenCalledWith('p1');
		expect(spies.imp).toHaveBeenCalledWith({ yaml: 'name: A' });
		expect(spies.swap).toHaveBeenCalledWith('j1', 'p1');
		expect(spies.avail).toHaveBeenCalledWith('p1');
		expect(spies.scrapers).toHaveBeenCalledWith('p1');
	});
});
