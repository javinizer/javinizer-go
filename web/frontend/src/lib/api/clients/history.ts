import type {
	HistoryListResponse,
	HistoryListParams,
	HistoryStats,
	DeleteHistoryBulkParams,
	DeleteHistoryBulkResponse,
	JobListResponse,
	JobListItem,
	OperationListResponse,
	RevertResultResponse,
	EventListResponse,
	EventListParams,
	EventStatsResponse,
	DeleteEventsParams,
	DeleteEventsResponse,
} from '../types';
import { BaseClient } from './common';

export class HistoryClient extends BaseClient {
	getHistory(params?: HistoryListParams): Promise<HistoryListResponse> {
		return this.request(this.withQuery('/api/v1/history', params && { ...params }));
	}
	getHistoryStats(): Promise<HistoryStats> {
		return this.request('/api/v1/history/stats');
	}
	async deleteHistory(id: number): Promise<void> {
		await this.del(`/api/v1/history/${id}`);
	}
	deleteHistoryBulk(params: DeleteHistoryBulkParams): Promise<DeleteHistoryBulkResponse> {
		return this.del(this.withQuery('/api/v1/history', { ...params }));
	}
}

export class JobsClient extends BaseClient {
	listOrganizedJobs(params?: {
		status?: string;
		phase?: string;
		limit?: number;
		offset?: number;
	}): Promise<JobListResponse> {
		return this.request(this.withQuery('/api/v1/jobs', params));
	}
	getJob(jobId: string): Promise<JobListItem> {
		return this.request(`/api/v1/jobs/${jobId}`);
	}
	getJobOperations(jobId: string): Promise<OperationListResponse> {
		return this.request(`/api/v1/jobs/${jobId}/operations`);
	}
	revertBatchJob(jobId: string): Promise<RevertResultResponse> {
		return this.post(`/api/v1/jobs/${jobId}/revert`);
	}
	revertJobOperation(jobId: string, movieId: string): Promise<RevertResultResponse> {
		return this.post(`/api/v1/jobs/${jobId}/operations/${movieId}/revert`);
	}
}

export class EventsClient extends BaseClient {
	listEvents(params?: EventListParams): Promise<EventListResponse> {
		return this.request(this.withQuery('/api/v1/events', params && { ...params }));
	}
	getEventStats(): Promise<EventStatsResponse> {
		return this.request('/api/v1/events/stats');
	}
	deleteEvents(params: DeleteEventsParams): Promise<DeleteEventsResponse> {
		return this.del(
			`/api/v1/events?${new URLSearchParams({ older_than_days: params.older_than_days.toString() })}`,
		);
	}
}
