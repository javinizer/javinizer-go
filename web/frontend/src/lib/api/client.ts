import {
	AuthClient,
	SystemClient,
	getAPIBaseURL,
	type BaseClient,
	type RequestOptions,
} from './clients/common';
import { JobClient, FileClient, ScraperClient } from './clients/jobs';
import { ActressClient } from './clients/actress';
import { ReplacementClient } from './clients/replacement';
import { HistoryClient, JobsClient, EventsClient } from './clients/history';
import { ConfigClient } from './clients/config';
import { R18DevClient } from './clients/r18dev';
import { ActressNameSyncClient } from './clients/actress-name-sync';
import { ProfileClient } from './clients/profiles';
import { TokenClient } from './clients/tokens';

type PublicMethods<T> = { [K in Exclude<keyof T, 'request'>]: T[K] };

interface APIClient
	extends
		PublicMethods<AuthClient>,
		PublicMethods<SystemClient>,
		PublicMethods<JobClient>,
		PublicMethods<FileClient>,
		PublicMethods<ScraperClient>,
		PublicMethods<ActressClient>,
		PublicMethods<ReplacementClient>,
		PublicMethods<HistoryClient>,
		PublicMethods<JobsClient>,
		PublicMethods<EventsClient>,
		PublicMethods<ConfigClient>,
		PublicMethods<ProfileClient>,
		PublicMethods<TokenClient> {}

class APIClient {
	readonly auth: AuthClient;
	readonly system: SystemClient;
	readonly jobs: JobClient;
	readonly files: FileClient;
	readonly scrapers: ScraperClient;
	readonly actresses: ActressClient;
	readonly replacements: ReplacementClient;
	readonly history: HistoryClient;
	readonly organizedJobs: JobsClient;
	readonly events: EventsClient;
	readonly config: ConfigClient;
	readonly r18dev: R18DevClient;
	readonly actressNameSync: ActressNameSyncClient;
	readonly profiles: ProfileClient;
	readonly tokens: TokenClient;

	constructor(baseURL?: string) {
		const url = baseURL ?? getAPIBaseURL();
		this.auth = new AuthClient(url);
		this.system = new SystemClient(url);
		this.jobs = new JobClient(url);
		this.files = new FileClient(url);
		this.scrapers = new ScraperClient(url);
		this.actresses = new ActressClient(url);
		this.replacements = new ReplacementClient(url);
		this.history = new HistoryClient(url);
		this.organizedJobs = new JobsClient(url);
		this.events = new EventsClient(url);
		this.config = new ConfigClient(url);
		this.r18dev = new R18DevClient(url);
		this.actressNameSync = new ActressNameSyncClient(url);
		this.profiles = new ProfileClient(url);
		this.tokens = new TokenClient(url);

		const delegated: BaseClient[] = [
			this.auth,
			this.system,
			this.jobs,
			this.files,
			this.scrapers,
			this.actresses,
			this.replacements,
			this.history,
			this.organizedJobs,
			this.events,
			this.config,
			this.profiles,
			this.tokens,
		];
		const self = this as unknown as Record<string, unknown>;
		for (const sub of delegated) {
			const record = sub as unknown as Record<string, unknown>;
			const keys = new Set([
				...Object.getOwnPropertyNames(Object.getPrototypeOf(sub)),
				...Object.keys(sub),
			]);
			for (const key of keys) {
				if (
					key === 'constructor' ||
					key === 'baseURL' ||
					key in APIClient.prototype ||
					typeof record[key] !== 'function'
				) {
					continue;
				}
				self[key] = (...args: unknown[]) =>
					(record[key] as (...a: unknown[]) => unknown).apply(sub, args);
			}
		}
	}

	public async request<T>(endpoint: string, options?: RequestInit): Promise<T> {
		return this.system.request<T>(endpoint, options);
	}

	async getProfile(id: string, effective?: boolean, options?: RequestOptions) {
		return this.profiles.getProfile(id, effective, options);
	}
}

export const apiClient = new APIClient();
export default apiClient;
