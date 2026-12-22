import type { DumpStatus, DumpSearchResult } from '../types';
import { BaseClient } from './common';

export class R18DevClient extends BaseClient {
	getDumpStatus(): Promise<DumpStatus> {
		return this.request('/api/v1/r18dev/dump/status');
	}
	async downloadDump(updateOnly = false): Promise<void> {
		await this.post(`/api/v1/r18dev/dump/${updateOnly ? 'update' : 'download'}`);
	}
	searchDump(query: string): Promise<DumpSearchResult> {
		return this.request(`/api/v1/r18dev/dump/search?${new URLSearchParams({ q: query })}`);
	}
	async clearDump(): Promise<void> {
		await this.del('/api/v1/r18dev/dump');
	}
	uploadDump(file: File): Promise<{ message: string }> {
		const form = new FormData();
		form.append('file', file, file.name);
		return this.post('/api/v1/r18dev/dump/upload', form);
	}
}
