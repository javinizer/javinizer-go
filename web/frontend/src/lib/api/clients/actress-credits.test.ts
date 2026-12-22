import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { jsonResponse } from '../../../../test/harness/fetch';
import { ActressClient } from './actress';

describe('ActressClient identity/credit endpoints', () => {
	const client = new ActressClient('http://api.test');
	let fetchMock: ReturnType<typeof vi.fn>;
	const api = 'http://api.test/api/v1/actresses';

	beforeEach(() => {
		fetchMock = vi.fn();
		vi.stubGlobal('fetch', fetchMock);
		ActressClient.setSessionID(null);
	});
	afterEach(() => {
		vi.unstubAllGlobals();
		ActressClient.setSessionID(null);
	});

	it('covers candidates list/dismiss/restore/promote, collisions list/resolve, and credit override/suppress', async () => {
		fetchMock.mockResolvedValueOnce(
			jsonResponse({ candidates: [{ id: 7, verified: false }], total: 1 }),
		);
		const listed = await client.listCandidates(25, 5);
		expect([listed.total, listed.candidates[0].verified]).toEqual([1, false]);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(`${api}/candidates?limit=25&offset=5`);
		expect(fetchMock.mock.calls.at(-1)![1].method).toBeUndefined();

		fetchMock.mockImplementation(() =>
			Promise.resolve(jsonResponse({ candidates: [], total: 0, ok: true })),
		);
		await client.listCandidates(10, 20, true);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(
			`${api}/candidates?limit=10&offset=20&dismissed=true`,
		);
		for (const action of ['dismiss', 'restore'] as const) {
			await client[`${action}Candidate`](7);
			const [url, init] = fetchMock.mock.calls.at(-1)!;
			expect(url).toBe(`${api}/candidates/7/${action}`);
			expect(init.method).toBe('POST');
			expect(init.body).toBeUndefined();
		}

		fetchMock.mockResolvedValueOnce(jsonResponse({ id: 7, verified: true, origin: 'user' }));
		expect((await client.promoteCandidate(7, { first_name: 'A', last_name: 'B' })).origin).toBe(
			'user',
		);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(`${api}/candidates/7/promote`);
		expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body)).toEqual({
			first_name: 'A',
			last_name: 'B',
		});

		fetchMock.mockResolvedValueOnce(
			jsonResponse({
				collisions: [
					{
						id: 3,
						credit_id: 9,
						movie_content_id: 'ipx700',
						field: 'credited_name',
						reported_value: 'Wrong',
						canonical_value: 'Right',
						status: 'open',
						occurrences: 2,
						sources_seen: 'dmm',
					},
				],
			}),
		);
		expect((await client.listCollisions('ipx700')).collisions[0].field).toBe('credited_name');
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(`${api}/collisions?movie_id=ipx700`);

		fetchMock.mockResolvedValueOnce(jsonResponse({ resolved: true, remaining_open: 0 }));
		expect(await client.resolveCollision(3, { resolution: 'keep_identity' })).toEqual({
			resolved: true,
			remaining_open: 0,
		});
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(`${api}/collisions/3/resolve`);
		expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body)).toEqual({
			resolution: 'keep_identity',
		});

		fetchMock.mockImplementation(() => Promise.resolve(jsonResponse({ ok: true })));
		await client.updateCreditOverride(11, 'Stage Name', true);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(`${api}/credits/11/override`);
		expect(fetchMock.mock.calls.at(-1)![1].method).toBe('POST');
		expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body)).toEqual({
			override_name: 'Stage Name',
			user_override: true,
		});
		await client.suppressCredit(11, true);
		expect(fetchMock.mock.calls.at(-1)![0]).toBe(`${api}/credits/11/suppress`);
		expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body)).toEqual({ suppressed: true });
	});
});
