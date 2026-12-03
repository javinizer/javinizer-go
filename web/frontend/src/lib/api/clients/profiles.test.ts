import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$app/environment', () => ({ browser: true }));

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

	function textResponse(body: string, status = 200) {
		return {
			ok: status >= 200 && status < 300,
			status,
			statusText: status === 200 ? 'OK' : 'Error',
			text: vi.fn().mockResolvedValue(body),
			json: vi.fn().mockImplementation(() => Promise.resolve(JSON.parse(body))),
		} as unknown as Response;
	}

	it('lists profiles via GET /api/v1/profiles', async () => {
		const payload = { profiles: [{ id: 'p1', slug: 'anime', name: 'Anime' }], total: 1 };
		fetchMock.mockResolvedValue(textResponse(JSON.stringify(payload)));

		const res = await client.listProfiles();

		expect(res).toEqual(payload);
		expect(fetchMock).toHaveBeenCalledWith(
			'http://api.test/api/v1/profiles',
			expect.objectContaining({ credentials: 'same-origin' }),
		);
	});

	it('gets a single profile with and without effective=true and encodes id', async () => {
		fetchMock.mockResolvedValue(textResponse(JSON.stringify({ id: 'p/1', slug: 'anime' })));

		await client.getProfile('p/1');
		expect(fetchMock.mock.calls[0][0]).toBe('http://api.test/api/v1/profiles/p%2F1');

		await client.getProfile('anime-4k', true);
		expect(fetchMock.mock.calls[1][0]).toBe(
			'http://api.test/api/v1/profiles/anime-4k?effective=true',
		);
	});

	it('creates a profile via POST /api/v1/profiles', async () => {
		const req = {
			name: 'Anime 4K',
			clone_from: 'base-slug',
			overrides: { output: { folder_format: '<ID>' } },
		};
		fetchMock.mockResolvedValue(textResponse(JSON.stringify({ id: 'p2', ...req }), 201));

		const res = await client.createProfile(req);

		expect(res.id).toBe('p2');
		expect(fetchMock).toHaveBeenCalledWith(
			'http://api.test/api/v1/profiles',
			expect.objectContaining({
				method: 'POST',
				body: JSON.stringify(req),
			}),
		);
	});

	it('updates a profile via PUT /api/v1/profiles/:id', async () => {
		const req = {
			name: 'Anime Updated',
			slug: 'anime-updated',
			description: 'desc',
			source_dir: '/in',
			destination_dir: '/out',
			default_apply_plan: null,
			selected_scrapers: ['dmm'],
			overrides: { file_matching: { min_size_mb: 50 } },
		};
		fetchMock.mockResolvedValue(textResponse(JSON.stringify({ id: 'p1', ...req })));

		const res = await client.updateProfile('p1', req);

		expect(res.slug).toBe('anime-updated');
		expect(fetchMock).toHaveBeenCalledWith(
			'http://api.test/api/v1/profiles/p1',
			expect.objectContaining({
				method: 'PUT',
				body: JSON.stringify(req),
			}),
		);
	});

	it('deletes a profile via DELETE /api/v1/profiles/:id', async () => {
		fetchMock.mockResolvedValue(textResponse('{"message":"Profile deleted successfully"}'));

		await expect(client.deleteProfile('p1')).resolves.toBeUndefined();
		expect(fetchMock).toHaveBeenCalledWith(
			'http://api.test/api/v1/profiles/p1',
			expect.objectContaining({ method: 'DELETE' }),
		);
	});

	it('exports raw YAML text without JSON parsing', async () => {
		const yaml = 'slug: anime\nname: Anime\n';
		fetchMock.mockResolvedValue(textResponse(yaml));

		const res = await client.exportProfile('anime');

		expect(res).toBe(yaml);
		expect(fetchMock).toHaveBeenCalledWith(
			'http://api.test/api/v1/profiles/anime/export',
			expect.objectContaining({ credentials: 'same-origin' }),
		);
	});

	it('propagates structured ApiError on failed exportProfile', async () => {
		fetchMock.mockResolvedValue({
			ok: false,
			status: 404,
			statusText: 'Not Found',
			json: vi.fn().mockResolvedValue({ error: 'profile not found' }),
		} as unknown as Response);

		await expect(client.exportProfile('missing')).rejects.toMatchObject({
			name: 'ApiError',
			message: 'profile not found',
			status: 404,
		});
		await expect(client.exportProfile('missing')).rejects.toBeInstanceOf(ApiError);
	});

	it('imports profile YAML accepting either { yaml } object or raw string', async () => {
		const yaml = 'name: Imported\nslug: imported\n';
		fetchMock.mockResolvedValue(textResponse(JSON.stringify({ id: 'p3', slug: 'imported' }), 201));

		await client.importProfile({ yaml });
		expect(fetchMock.mock.calls[0][0]).toBe('http://api.test/api/v1/profiles/import');
		expect(fetchMock.mock.calls[0][1]).toMatchObject({
			method: 'POST',
			body: JSON.stringify({ yaml }),
		});

		await client.importProfile(yaml);
		expect(fetchMock.mock.calls[1][1]).toMatchObject({
			method: 'POST',
			body: JSON.stringify({ yaml }),
		});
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

	function jsonResponse(data: unknown) {
		const text = JSON.stringify(data);
		return {
			ok: true,
			status: 200,
			statusText: 'OK',
			text: vi.fn().mockResolvedValue(text),
		} as unknown as Response;
	}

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
			expect.objectContaining({
				method: 'PATCH',
				body: JSON.stringify({ profile_id: 'prof-2' }),
			}),
		);

		await jobClient.updateBatchJobProfile('job-1', null);
		expect(fetchMock.mock.calls[1][1]).toMatchObject({
			method: 'PATCH',
			body: JSON.stringify({ profile_id: '' }),
		});
	});

	it('sends ?profile_id= only when non-empty in getAvailableScrapers and getScrapers', async () => {
		fetchMock.mockResolvedValue(
			jsonResponse({
				scrapers: [{ name: 'dmm', display_title: 'DMM', enabled: true }],
			}),
		);

		await scraperClient.getAvailableScrapers();
		expect(fetchMock.mock.calls[0][0]).toBe('http://api.test/api/v1/scrapers');

		await scraperClient.getAvailableScrapers('');
		expect(fetchMock.mock.calls[1][0]).toBe('http://api.test/api/v1/scrapers');

		await scraperClient.getAvailableScrapers(null);
		expect(fetchMock.mock.calls[2][0]).toBe('http://api.test/api/v1/scrapers');

		await scraperClient.getAvailableScrapers('anime 4k');
		expect(fetchMock.mock.calls[3][0]).toBe('http://api.test/api/v1/scrapers?profile_id=anime+4k');

		const scrapers = await scraperClient.getScrapers('prof-1');
		expect(fetchMock.mock.calls[4][0]).toBe('http://api.test/api/v1/scrapers?profile_id=prof-1');
		expect(scrapers).toEqual([{ name: 'dmm', display_title: 'DMM', enabled: true, options: {} }]);
	});

	it('wires profile and job-profile facade methods on apiClient', async () => {
		const listSpy = vi
			.spyOn(apiClient.profiles, 'listProfiles')
			.mockResolvedValue({ profiles: [], total: 0 });
		const getSpy = vi.spyOn(apiClient.profiles, 'getProfile').mockResolvedValue({} as never);
		const createSpy = vi.spyOn(apiClient.profiles, 'createProfile').mockResolvedValue({} as never);
		const updateSpy = vi.spyOn(apiClient.profiles, 'updateProfile').mockResolvedValue({} as never);
		const deleteSpy = vi.spyOn(apiClient.profiles, 'deleteProfile').mockResolvedValue();
		const exportSpy = vi.spyOn(apiClient.profiles, 'exportProfile').mockResolvedValue('slug: a');
		const importSpy = vi.spyOn(apiClient.profiles, 'importProfile').mockResolvedValue({} as never);
		const swapSpy = vi
			.spyOn(apiClient.jobs, 'updateBatchJobProfile')
			.mockResolvedValue({} as never);
		const availSpy = vi
			.spyOn(apiClient.scrapers, 'getAvailableScrapers')
			.mockResolvedValue({ scrapers: [] });
		const scrapersSpy = vi.spyOn(apiClient.scrapers, 'getScrapers').mockResolvedValue([]);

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

		expect(listSpy).toHaveBeenCalledOnce();
		expect(getSpy).toHaveBeenCalledWith('p1', true, undefined);
		expect(createSpy).toHaveBeenCalledWith({ name: 'A' });
		expect(updateSpy).toHaveBeenCalledOnce();
		expect(deleteSpy).toHaveBeenCalledWith('p1');
		expect(exportSpy).toHaveBeenCalledWith('p1');
		expect(importSpy).toHaveBeenCalledWith({ yaml: 'name: A' });
		expect(swapSpy).toHaveBeenCalledWith('j1', 'p1');
		expect(availSpy).toHaveBeenCalledWith('p1');
		expect(scrapersSpy).toHaveBeenCalledWith('p1');
	});
});
