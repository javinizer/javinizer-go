import type {
	CreateProfileRequest,
	ListProfilesResponse,
	ProfileResponse,
	UpdateProfileRequest,
} from '../types';
import { BaseClient, type RequestOptions } from './common';

export class ProfileClient extends BaseClient {
	listProfiles(options?: RequestOptions): Promise<ListProfilesResponse> {
		return this.request('/api/v1/profiles', options);
	}
	getProfile(id: string, effective = false, options?: RequestOptions): Promise<ProfileResponse> {
		return this.request(
			`/api/v1/profiles/${encodeURIComponent(id)}${effective ? '?effective=true' : ''}`,
			options,
		);
	}
	createProfile(request: CreateProfileRequest): Promise<ProfileResponse> {
		return this.post('/api/v1/profiles', request);
	}
	updateProfile(id: string, request: UpdateProfileRequest): Promise<ProfileResponse> {
		return this.put(`/api/v1/profiles/${encodeURIComponent(id)}`, request);
	}
	async deleteProfile(id: string): Promise<void> {
		await this.del(`/api/v1/profiles/${encodeURIComponent(id)}`);
	}
	exportProfile(id: string): Promise<string> {
		return this.requestText(`/api/v1/profiles/${encodeURIComponent(id)}/export`);
	}
	importProfile(input: string | { yaml: string }): Promise<ProfileResponse> {
		return this.post(
			'/api/v1/profiles/import',
			typeof input === 'string' ? { yaml: input } : { yaml: input.yaml },
		);
	}
}
