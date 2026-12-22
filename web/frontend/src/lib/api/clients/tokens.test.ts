import { describe, it, expect, vi, beforeEach } from 'vitest';
import { TokenClient } from './tokens';

describe('TokenClient', () => {
	let client: TokenClient;
	let mockRequest: ReturnType<typeof vi.spyOn>;

	beforeEach(() => {
		vi.clearAllMocks();
		client = new TokenClient('');
		mockRequest = vi.spyOn(client, 'request');
	});

	it('covers list/create/revoke/regenerate endpoints and error propagation', async () => {
		const listed = {
			tokens: [
				{
					id: 'abc123',
					token_prefix: 'abcd1234',
					name: 'test',
					created_at: '2026-01-01T00:00:00Z',
					last_used_at: null,
					revoked_at: null,
				},
			],
			count: 1,
		};
		mockRequest.mockResolvedValueOnce(listed);
		expect(await client.listTokens()).toEqual(listed);
		expect(mockRequest).toHaveBeenLastCalledWith('/api/v1/tokens');

		mockRequest.mockRejectedValueOnce(new Error('Network error'));
		await expect(client.listTokens()).rejects.toThrow('Network error');

		const created = {
			token: 'jv_abcd1234567890',
			id: 'new-id',
			name: 'my-token',
			created_at: '2026-01-01T00:00:00Z',
		};
		mockRequest.mockResolvedValue(created);
		expect(await client.createToken('my-token')).toEqual(created);
		expect(mockRequest).toHaveBeenLastCalledWith('/api/v1/tokens', {
			method: 'POST',
			body: JSON.stringify({ name: 'my-token' }),
		});
		await client.createToken();
		expect(mockRequest).toHaveBeenLastCalledWith('/api/v1/tokens', {
			method: 'POST',
			body: JSON.stringify({ name: '' }),
		});

		mockRequest.mockResolvedValueOnce(undefined);
		await client.revokeToken('token/id 123');
		expect(mockRequest).toHaveBeenLastCalledWith('/api/v1/tokens/token%2Fid%20123', {
			method: 'DELETE',
		});

		const regenerated = {
			...created,
			token: 'jv_newtoken123456',
			id: 'existing/id',
			name: 'regenerated',
		};
		mockRequest.mockResolvedValueOnce(regenerated);
		expect(await client.regenerateToken('existing/id')).toEqual(regenerated);
		expect(mockRequest).toHaveBeenLastCalledWith('/api/v1/tokens/existing%2Fid/regenerate', {
			method: 'POST',
		});
	});
});
