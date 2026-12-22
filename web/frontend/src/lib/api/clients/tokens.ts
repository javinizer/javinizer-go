import type { CreateTokenResponse, TokenListResponse } from '$lib/types/token';
import { BaseClient } from './common';

export class TokenClient extends BaseClient {
	listTokens(): Promise<TokenListResponse> {
		return this.request('/api/v1/tokens');
	}
	createToken(name?: string): Promise<CreateTokenResponse> {
		return this.post('/api/v1/tokens', { name: name ?? '' });
	}
	async revokeToken(id: string): Promise<void> {
		await this.del(`/api/v1/tokens/${encodeURIComponent(id)}`);
	}
	regenerateToken(id: string): Promise<CreateTokenResponse> {
		return this.post(`/api/v1/tokens/${encodeURIComponent(id)}/regenerate`);
	}
}
