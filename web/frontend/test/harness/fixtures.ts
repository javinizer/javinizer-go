import type {
	AvailableScrapersResponse,
	CreditCollision,
	DumpStatus,
	OperationItem,
	ProgressMessage,
	RevertResultResponse,
} from '$lib/api/types';
import type { ActressNameSyncJob, ActressNameSyncSource } from '$lib/api/types/actress-name-sync';

export function makeDumpStatus(overrides: Partial<DumpStatus> = {}): DumpStatus {
	return {
		present: false,
		enabled: true,
		running: false,
		path: '/synthetic/dump.db',
		...overrides,
	};
}

export function makeOperation(overrides: Partial<OperationItem> = {}): OperationItem {
	return {
		id: 1,
		movie_id: 'TEST-001',
		original_path: '/incoming/TEST-001.mp4',
		new_path: '/library/TEST-001.mp4',
		operation_type: 'move',
		revert_status: 'applied',
		in_place_renamed: false,
		created_at: '2026-01-01T00:00:00Z',
		...overrides,
	};
}

export function makeRevertResult(
	overrides: Partial<RevertResultResponse> = {},
): RevertResultResponse {
	return {
		job_id: 'undo-job',
		status: 'reverted',
		total: 1,
		succeeded: 1,
		failed: 0,
		skipped: 0,
		...overrides,
	};
}

export function makeProgressMessage(overrides: Partial<ProgressMessage> = {}): ProgressMessage {
	return {
		job_id: 'job-1',
		file_index: 0,
		file_path: '',
		status: 'pending',
		progress: 0,
		message: '',
		...overrides,
	};
}

export function makeCollision(overrides: Partial<CreditCollision> = {}): CreditCollision {
	return {
		id: 1,
		credit_id: 1,
		movie_content_id: 'movie-1',
		field: 'identity_link',
		reported_value: 'Candidate Name',
		canonical_value: 'Candidate Name',
		status: 'open',
		occurrences: 1,
		current_actress_id: 7,
		allowed_resolutions: ['adopt_canonical', 'reassign'],
		...overrides,
	};
}

export function makeSyncSource(
	overrides: Partial<ActressNameSyncSource> = {},
): ActressNameSyncSource {
	return {
		source_key: 'v1:r18dev:MQ',
		source_id: '1',
		japanese_name: '名前',
		aliases: ['alias'],
		source_url: 'https://example.test/1',
		observed_at: '2026-10-25T00:00:00Z',
		...overrides,
	};
}

export function makeSyncJob(overrides: Partial<ActressNameSyncJob> = {}): ActressNameSyncJob {
	return {
		id: 'job-a',
		snapshot_digest: 'b'.repeat(64),
		created_at: '2026-10-25T00:00:00Z',
		cancelled: false,
		status: 'completed',
		counts: { applied: 1 },
		...overrides,
	};
}

export function makeEvidenceReport(snapshotDigest = 'A') {
	return {
		outcome: 'evidence_available' as const,
		admitted_at: 'stored',
		snapshot_digest: snapshotDigest,
		observations: [],
	};
}

export function makeBrowseConfig(operation_mode = 'organize') {
	return {
		output: { folder_format: '', file_format: '', subfolder_format: [], operation_mode },
		api: { security: { allowed_directories: [] } },
	};
}

export function makeAvailableScrapers(): AvailableScrapersResponse {
	return {
		scrapers: [
			{
				name: 'r18dev',
				display_title: 'R18.dev',
				enabled: true,
				options: [
					{
						key: 'language',
						label: 'Language',
						description: 'Metadata language',
						type: 'select',
						default: 'en',
						choices: [
							{ value: 'en', label: 'English' },
							{ value: 'ja', label: 'Japanese' },
						],
					},
					{ key: 'user_agent', label: 'User-Agent', description: 'UA override', type: 'string' },
					{
						key: 'proxy.enabled',
						label: 'Proxy Enabled',
						description: 'Use proxy',
						type: 'boolean',
					},
					{ key: 'proxy.profile', label: 'Proxy Profile', description: 'Profile', type: 'select' },
					{
						key: 'download_proxy.enabled',
						label: 'DL Proxy',
						description: 'DL proxy',
						type: 'boolean',
					},
				],
			},
			{
				name: 'dmm',
				display_title: 'DMM/Fanza',
				enabled: true,
				options: [
					{ key: 'use_browser', label: 'Use Browser', description: 'Use browser', type: 'boolean' },
					{
						key: 'scrape_actress',
						label: 'Scrape Actress',
						description: 'Scrape actress',
						type: 'boolean',
					},
					{
						key: 'placeholder_threshold',
						label: 'Placeholder Threshold',
						description: 'KB threshold',
						type: 'number',
						default: 10,
					},
					{ key: 'api_key', label: 'API Key', description: 'Secret key', type: 'password' },
					{ key: 'base_url', label: 'Base URL', description: 'Endpoint', type: 'string' },
					{ key: 'cookies', label: 'Cookies', description: 'Session cookies', type: 'string' },
					{
						key: 'proxy.enabled',
						label: 'Proxy Enabled',
						description: 'Use proxy',
						type: 'boolean',
					},
				],
			},
		],
	};
}
