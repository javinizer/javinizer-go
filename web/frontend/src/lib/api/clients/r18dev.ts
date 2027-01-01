import type { DumpStatus, DumpSearchResult, LatestDump } from '../types';
import { BaseClient } from './common';

export class R18DevClient extends BaseClient {
	getDumpStatus(): Promise<DumpStatus> {
		return this.request('/api/v1/r18dev/dump/status');
	}
	getLatestDump(): Promise<LatestDump> {
		return this.request('/api/v1/r18dev/dump/latest');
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
	/** Desktop webviews can't carry the file, so the app picks and sends it natively. Resolves to false when the user cancels. */
	async uploadDumpFromDesktop(): Promise<boolean> {
		return (await this.post<{ message: string } | undefined>('/desktop/upload-dump')) !== undefined;
	}
}
