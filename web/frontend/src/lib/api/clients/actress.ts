import type {
	ActressListParams,
	ActressListResponse,
	ActressUpsertRequest,
	CandidatePromotionRequest,
	Actress,
	ActressMergePreviewRequest,
	ActressMergePreviewResponse,
	ActressMergeRequest,
	ActressMergeResponse,
	ActressesImportRequest,
	ImportResponse,
	ActressAliasGroup,
	CandidateListResponse,
	CreditCollision,
	CollisionResolveRequest,
} from '../types';
import { BaseClient } from './common';

export class ActressClient extends BaseClient {
	listActresses(params?: ActressListParams): Promise<ActressListResponse> {
		return this.request(
			this.withQuery('/api/v1/actresses', {
				limit: params?.limit,
				offset: params?.offset,
				q: params?.q,
				filter: params?.filter,
				sort_by: params?.sort_by,
				sort_order: params?.sort_order,
			}),
		);
	}
	searchActresses(query: string): Promise<Actress[]> {
		return this.request(`/api/v1/actresses/search?${new URLSearchParams({ q: query })}`);
	}
	getActress(id: number): Promise<Actress> {
		return this.request(`/api/v1/actresses/${id}`);
	}
	createActress(request: ActressUpsertRequest): Promise<Actress> {
		return this.post('/api/v1/actresses', request);
	}
	updateActress(id: number, request: ActressUpsertRequest): Promise<Actress> {
		return this.put(`/api/v1/actresses/${id}`, request);
	}
	async deleteActress(id: number): Promise<void> {
		await this.del(`/api/v1/actresses/${id}`);
	}
	previewActressMerge(request: ActressMergePreviewRequest): Promise<ActressMergePreviewResponse> {
		return this.post('/api/v1/actresses/merge/preview', request);
	}
	mergeActresses(request: ActressMergeRequest): Promise<ActressMergeResponse> {
		return this.post('/api/v1/actresses/merge', request);
	}
	exportActresses(): Promise<Actress[]> {
		return this.request('/api/v1/actresses/export', { method: 'GET' });
	}
	importActresses(request: ActressesImportRequest): Promise<ImportResponse> {
		return this.post('/api/v1/actresses/import', request);
	}
	listCandidates(limit = 50, offset = 0, dismissed = false): Promise<CandidateListResponse> {
		const query = new URLSearchParams({ limit: limit.toString(), offset: offset.toString() });
		if (dismissed) query.set('dismissed', 'true');
		return this.request(`/api/v1/actresses/candidates?${query}`);
	}
	promoteCandidate(id: number, request: CandidatePromotionRequest = {}): Promise<Actress> {
		return this.post(`/api/v1/actresses/candidates/${id}/promote`, request);
	}
	async dismissCandidate(id: number): Promise<void> {
		await this.post(`/api/v1/actresses/candidates/${id}/dismiss`);
	}
	async restoreCandidate(id: number): Promise<void> {
		await this.post(`/api/v1/actresses/candidates/${id}/restore`);
	}
	listCollisions(movieId: string): Promise<{ collisions: CreditCollision[] }> {
		return this.request(
			`/api/v1/actresses/collisions?${new URLSearchParams({ movie_id: movieId })}`,
		);
	}
	resolveCollision(
		id: number,
		request: CollisionResolveRequest,
	): Promise<{ resolved: boolean; remaining_open: number }> {
		return this.post(`/api/v1/actresses/collisions/${id}/resolve`, request);
	}
	async updateCreditOverride(
		creditId: number,
		overrideName: string,
		userOverride: boolean,
	): Promise<void> {
		await this.post(`/api/v1/actresses/credits/${creditId}/override`, {
			override_name: overrideName,
			user_override: userOverride,
		});
	}
	async suppressCredit(creditId: number, suppressed: boolean): Promise<void> {
		await this.post(`/api/v1/actresses/credits/${creditId}/suppress`, { suppressed });
	}
	getAliasGroup(name: string): Promise<ActressAliasGroup> {
		return this.request(`/api/v1/actresses/alias-group?${new URLSearchParams({ name })}`);
	}
}
