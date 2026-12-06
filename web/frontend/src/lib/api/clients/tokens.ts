import type { CreateTokenResponse, TokenListResponse } from '$lib/types/token';
import { BaseClient } from './common';

export class TokenClient extends BaseClient {
	async listTokens(): Promise<TokenListResponse> {
		return this.request<TokenListResponse>('/api/v1/tokens');
	}

	async createToken(name?: string): Promise<CreateTokenResponse> {
		return this.request<CreateTokenResponse>('/api/v1/tokens', {
			method: 'POST',
			body: JSON.stringify({ name: name ?? '' }),
		});
	}

	async revokeToken(id: string): Promise<void> {
		await this.request(`/api/v1/tokens/${encodeURIComponent(id)}`, {
			method: 'DELETE',
		});
	}

	async regenerateToken(id: string): Promise<CreateTokenResponse> {
		return this.request<CreateTokenResponse>(
			`/api/v1/tokens/${encodeURIComponent(id)}/regenerate`,
			{
				method: 'POST',
			},
		);
	}
}
