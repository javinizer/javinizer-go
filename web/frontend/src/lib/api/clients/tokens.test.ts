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

	describe('listTokens', () => {
		it('calls GET /api/v1/tokens and returns typed response', async () => {
			const mockResponse = {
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
			mockRequest.mockResolvedValue(mockResponse);

			const result = await client.listTokens();

			expect(mockRequest).toHaveBeenCalledWith('/api/v1/tokens');
			expect(result).toEqual(mockResponse);
		});

		it('propagates errors', async () => {
			mockRequest.mockRejectedValue(new Error('Network error'));

			await expect(client.listTokens()).rejects.toThrow('Network error');
		});
	});

	describe('createToken', () => {
		it('calls POST /api/v1/tokens with name', async () => {
			const mockResponse = {
				token: 'jv_abcd1234567890',
				id: 'new-id',
				name: 'my-token',
				created_at: '2026-01-01T00:00:00Z',
			};
			mockRequest.mockResolvedValue(mockResponse);

			const result = await client.createToken('my-token');

			expect(mockRequest).toHaveBeenCalledWith('/api/v1/tokens', {
				method: 'POST',
				body: JSON.stringify({ name: 'my-token' }),
			});
			expect(result).toEqual(mockResponse);
		});

		it('sends empty name when no name provided', async () => {
			mockRequest.mockResolvedValue({
				token: 'jv_abcd1234567890',
				id: 'new-id',
				name: '',
				created_at: '2026-01-01T00:00:00Z',
			});

			await client.createToken();

			expect(mockRequest).toHaveBeenCalledWith('/api/v1/tokens', {
				method: 'POST',
				body: JSON.stringify({ name: '' }),
			});
		});
	});

	describe('revokeToken', () => {
		it('calls DELETE /api/v1/tokens/:id with encoded id', async () => {
			mockRequest.mockResolvedValue(undefined);

			await client.revokeToken('token/id 123');

			expect(mockRequest).toHaveBeenCalledWith('/api/v1/tokens/token%2Fid%20123', {
				method: 'DELETE',
			});
		});
	});

	describe('regenerateToken', () => {
		it('calls POST /api/v1/tokens/:id/regenerate with encoded id', async () => {
			const mockResponse = {
				token: 'jv_newtoken123456',
				id: 'existing/id',
				name: 'regenerated',
				created_at: '2026-01-01T00:00:00Z',
			};
			mockRequest.mockResolvedValue(mockResponse);

			const result = await client.regenerateToken('existing/id');

			expect(mockRequest).toHaveBeenCalledWith('/api/v1/tokens/existing%2Fid/regenerate', {
				method: 'POST',
			});
			expect(result).toEqual(mockResponse);
		});
	});
});
