import type {
	CreateProfileRequest,
	ListProfilesResponse,
	ProfileResponse,
	UpdateProfileRequest,
} from '../types';
import { BaseClient, type RequestOptions } from './common';

export class ProfileClient extends BaseClient {
	async listProfiles(options?: RequestOptions): Promise<ListProfilesResponse> {
		return this.request<ListProfilesResponse>('/api/v1/profiles', options);
	}

	async getProfile(
		id: string,
		effective = false,
		options?: RequestOptions,
	): Promise<ProfileResponse> {
		const query = effective ? '?effective=true' : '';
		return this.request<ProfileResponse>(
			`/api/v1/profiles/${encodeURIComponent(id)}${query}`,
			options,
		);
	}

	async createProfile(request: CreateProfileRequest): Promise<ProfileResponse> {
		return this.request<ProfileResponse>('/api/v1/profiles', {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	async updateProfile(id: string, request: UpdateProfileRequest): Promise<ProfileResponse> {
		return this.request<ProfileResponse>(`/api/v1/profiles/${encodeURIComponent(id)}`, {
			method: 'PUT',
			body: JSON.stringify(request),
		});
	}

	async deleteProfile(id: string): Promise<void> {
		await this.request(`/api/v1/profiles/${encodeURIComponent(id)}`, {
			method: 'DELETE',
		});
	}

	async exportProfile(id: string): Promise<string> {
		return this.requestText(`/api/v1/profiles/${encodeURIComponent(id)}/export`);
	}

	async importProfile(input: string | { yaml: string }): Promise<ProfileResponse> {
		const body = typeof input === 'string' ? { yaml: input } : { yaml: input.yaml };
		return this.request<ProfileResponse>('/api/v1/profiles/import', {
			method: 'POST',
			body: JSON.stringify(body),
		});
	}
}
