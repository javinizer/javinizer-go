import { afterEach, describe, expect, it, vi } from 'vitest';
import { createActressNameSyncController } from './actress-name-sync.svelte';
import { ActressNameSyncClient } from '$lib/api/clients/actress-name-sync';
import { ApiError } from '$lib/api/clients/common';
import type { ActressNameSyncJob, ActressNameSyncSource } from '$lib/api/types/actress-name-sync';
import { deferred } from '$lib/test-fixtures';

const key = 'javinizer.offline-name-sync.submitted-review';
const nonce = 'a'.repeat(64);
const source: ActressNameSyncSource = {
	source_key: 'v1:r18dev:MQ',
	source_id: '1',
	japanese_name: '名前',
	aliases: ['alias'],
	source_url: 'https://example.test/1',
	observed_at: '2026-10-25T00:00:00Z',
};
const actor = { id: 17, first_name: 'Candidate', japanese_name: '旧名' };
const job: ActressNameSyncJob = {
	id: 'job-a',
	snapshot_digest: 'b'.repeat(64),
	created_at: '2026-10-25T00:00:00Z',
	cancelled: false,
	status: 'completed',
	counts: { applied: 1 },
};
const makeReview = (extra: Record<string, unknown> = {}) => ({
	review_id: nonce,
	expires_at: '2030-01-01T00:00:00Z',
	artifact_digest: 'digest',
	max_age_seconds: 3600,
	proposals: [{ actress_id: 17, source, before_name: '旧名', after_name: '名前' }],
	...extra,
});

const active: ReturnType<typeof createActressNameSyncController>[] = [];
function setup(initial?: string) {
	const values = new Map<string, string>(initial ? [[key, initial]] : []);
	const storage = {
		getItem: vi.fn((k: string) => values.get(k) ?? null),
		setItem: vi.fn((k: string, v: string) => void values.set(k, v)),
		removeItem: vi.fn((k: string) => void values.delete(k)),
	};
	const client = new ActressNameSyncClient('http://unused.test');
	const api = {
		status: vi.spyOn(client, 'status').mockResolvedValue({
			enabled: true,
			available: true,
			artifact_digest: 'digest',
			record_count: 1,
			recovered: false,
			max_age_seconds: 3600,
			restart_required_for_config_changes: true,
		}),
		sources: vi
			.spyOn(client, 'sources')
			.mockResolvedValue({ items: [source], next_offset: null, artifact_digest: 'digest' }),
		review: vi.spyOn(client, 'review').mockResolvedValue(makeReview()),
		reload: vi.spyOn(client, 'reload').mockImplementation(() => client.status()),
		confirm: vi.spyOn(client, 'confirm').mockResolvedValue(job),
		jobs: vi.spyOn(client, 'jobs').mockResolvedValue({ items: [job] }),
		job: vi.spyOn(client, 'job').mockResolvedValue(job),
		tasks: vi.spyOn(client, 'tasks').mockResolvedValue({
			items: [
				{
					id: 1,
					actress_id: 17,
					source_key: source.source_key,
					before_name: '旧名',
					after_name: '名前',
					status: 'applied',
				},
			],
			next_offset: null,
		}),
		cancel: vi
			.spyOn(client, 'cancel')
			.mockResolvedValue({ ...job, status: 'cancelled', cancelled: true }),
	};
	const changed = vi.fn();
	const c = createActressNameSyncController({
		client,
		storage,
		changed,
		now: () => Date.parse('2026-10-25'),
	});
	active.push(c);
	return { c, api, storage, changed };
}
const flush = async () => {
	await Promise.resolve();
	await Promise.resolve();
};
const open = async (h: ReturnType<typeof setup>) => {
	h.c.open([actor]);
	await flush();
};
const choose = async (h: ReturnType<typeof setup>) => {
	await open(h);
	h.c.setQuery('Candidate');
	await h.c.searchSources();
	h.c.chooseSource(source);
};
const review = async (h: ReturnType<typeof setup>) => {
	await choose(h);
	await h.c.requestReview();
};

afterEach(() => {
	active.splice(0).forEach((c) => c.close());
	vi.useRealTimers();
	vi.restoreAllMocks();
});

describe('offline name sync controller', () => {
	it('snapshots/deduplicates actors, never writes on browse/dismiss, and enforces query/selection/duplicate limits', async () => {
		const h = setup();
		h.c.open([actor, actor, { id: 0 }, { id: 18, first_name: 'Candidate' }]);
		expect(h.c.actors.map((a) => a.id)).toEqual([17, 18]);
		actor.first_name = 'Changed';
		expect(h.c.actors[0].name).toBe('Candidate');
		actor.first_name = 'Candidate';
		await flush();
		await h.c.searchSources();
		h.c.chooseSource({ ...source, source_key: 'unlisted' });
		expect(h.c.choices).toEqual({});
		h.c.chooseSource(source);
		h.c.selectActor(18);
		await h.c.searchSources();
		h.c.chooseSource(source);
		expect(h.c.errorCode).toBe('SYNC_DUPLICATE_SOURCE');
		expect(h.c.choices[18]).toBeUndefined();

		await h.c.showHistory();
		h.c.backToChoices();
		h.c.close();
		await open(h);
		expect(h.api.review).not.toHaveBeenCalled();
		expect(h.api.confirm).not.toHaveBeenCalled();
		expect(h.api.cancel).not.toHaveBeenCalled();
		expect(h.c.choices).toEqual({});

		h.c.setQuery('名'.repeat(43));
		await h.c.searchSources();
		expect(h.api.sources).toHaveBeenCalledTimes(2);
		expect(h.c.errorCode).toBe('SYNC_QUERY_LIMIT');
		h.c.open(Array.from({ length: 501 }, (_, i) => ({ id: i + 1 })));
		await h.c.requestReview();
		expect(h.api.review).not.toHaveBeenCalled();
		expect(h.c.errorCode).toBe('SYNC_SELECTION_LIMIT');
	});

	it('requires review and consent, locks concurrent review/confirm clicks, and posts exact identities', async () => {
		const h = setup();
		await choose(h);
		await h.c.confirm();
		expect(h.api.confirm).not.toHaveBeenCalled();

		const revReq = deferred<Awaited<ReturnType<typeof h.api.review>>>();
		h.api.review.mockReturnValueOnce(revReq.promise);
		const pRev = h.c.requestReview();
		await h.c.requestReview();
		expect(h.api.review).toHaveBeenCalledTimes(1);
		expect(h.api.review.mock.calls[0][0]).toEqual([
			{ actress_id: 17, source_key: source.source_key },
		]);
		revReq.resolve(makeReview({ proposals: [] }));
		await pRev;

		await h.c.confirm();
		expect(h.api.confirm).not.toHaveBeenCalled();
		h.c.setConsent(true);
		const confReq = deferred<ActressNameSyncJob>();
		h.api.confirm.mockReturnValueOnce(confReq.promise);
		const pConf = h.c.confirm();
		await h.c.confirm();
		expect(h.api.confirm).toHaveBeenCalledTimes(1);
		expect(h.storage.getItem(key)).toBe(nonce);
		confReq.resolve(job);
		await pConf;
		expect(h.api.confirm).toHaveBeenCalledExactlyOnceWith(nonce, expect.any(AbortSignal));
		expect(h.c.step).toBe('job');
		expect(h.storage.getItem(key)).toBeNull();
	});

	it.each([
		{ enabled: false, available: true },
		{ enabled: true, available: false },
	])('permits only history when unavailable: %j', async (status) => {
		const h = setup();
		h.api.status.mockResolvedValue({
			...status,
			record_count: 0,
			recovered: false,
			max_age_seconds: 0,
			restart_required_for_config_changes: true,
		});
		await open(h);
		await h.c.searchSources();
		await h.c.requestReview();
		await h.c.showHistory();
		expect(h.api.sources).not.toHaveBeenCalled();
		expect(h.api.review).not.toHaveBeenCalled();
		expect(h.api.jobs).toHaveBeenCalledTimes(1);
	});

	it('fences stale source/status/review/confirm/job/task/history responses across navigation and close/reopen', async () => {
		const h = setup();
		await open(h);
		const srcReq = deferred<Awaited<ReturnType<typeof h.api.sources>>>();
		h.api.sources.mockReturnValueOnce(srcReq.promise);
		const pSrc = h.c.searchSources();
		const sig = h.api.sources.mock.calls[0][1]!;
		h.c.setQuery('new');
		expect(sig.aborted).toBe(true);
		srcReq.resolve({ items: [source], next_offset: null, artifact_digest: 'digest' });
		await pSrc;
		expect(h.c.sourceItems).toEqual([]);
		expect(h.c.query).toBe('new');

		const h2 = setup();
		await choose(h2);
		const rev1 = deferred<Awaited<ReturnType<typeof h2.api.review>>>();
		h2.api.review.mockReturnValueOnce(rev1.promise);
		const p1 = h2.c.requestReview();
		h2.c.backToChoices();
		rev1.resolve(makeReview({ proposals: [] }));
		await p1;
		expect(h2.c.review).toBeNull();
		expect(h2.c.consent).toBe(false);

		const rev2 = deferred<Awaited<ReturnType<typeof h2.api.review>>>();
		h2.api.review.mockReturnValueOnce(rev2.promise);
		const p2 = h2.c.requestReview();
		h2.c.close();
		await open(h2);
		rev2.resolve(makeReview({ proposals: [] }));
		await p2;
		expect(h2.c.review).toBeNull();
		expect(h2.c.step).toBe('choose');
		expect(h2.c.busy).toBeNull();

		const h3 = setup();
		const statusReq = deferred<Awaited<ReturnType<typeof h3.api.status>>>();
		h3.api.status.mockReturnValueOnce(statusReq.promise);
		h3.c.open([actor]);
		h3.c.close();
		await open(h3);
		statusReq.reject(new ApiError('old', 'SYNC_DISABLED'));
		await Promise.resolve();
		expect(h3.c.info?.enabled).toBe(true);
		expect(h3.c.errorCode).toBe('');

		const h4 = setup();
		h4.c.open([actor, { id: 18 }]);
		await flush();
		const sErr = deferred<Awaited<ReturnType<typeof h4.api.sources>>>();
		h4.api.sources.mockReturnValueOnce(sErr.promise);
		const pErr = h4.c.searchSources();
		h4.c.selectActor(18);
		sErr.reject(new Error('old'));
		await pErr;
		expect(h4.c.errorCode).toBe('');
		expect(h4.c.sourceLoading).toBe(false);

		const h5 = setup();
		await review(h5);
		h5.c.setConsent(true);
		const confReq = deferred<ActressNameSyncJob>();
		h5.api.confirm.mockReturnValueOnce(confReq.promise);
		const pConf = h5.c.confirm();
		h5.c.close();
		await open(h5);
		confReq.resolve(job);
		await pConf;
		expect(h5.c.step).toBe('choose');
		expect(h5.api.job).not.toHaveBeenCalled();
		expect(h5.changed).not.toHaveBeenCalled();

		const h6 = setup();
		await open(h6);
		const oldJob = deferred<ActressNameSyncJob>();
		h6.api.job.mockReturnValueOnce(oldJob.promise);
		const pOld = h6.c.openJob('old');
		expect(h6.api.tasks).not.toHaveBeenCalled();
		await h6.c.openJob('new');
		oldJob.resolve({ ...job, id: 'old' });
		await pOld;
		expect(h6.api.tasks).not.toHaveBeenCalledWith('old', expect.anything(), expect.anything());
		expect(h6.c.job?.id).toBe('job-a');

		const oldTasks = deferred<Awaited<ReturnType<typeof h6.api.tasks>>>();
		h6.api.tasks.mockReturnValueOnce(oldTasks.promise);
		const pTasks = h6.c.openJob('old');
		await flush();
		await h6.c.showHistory();
		oldTasks.resolve({ items: [], next_offset: null });
		await pTasks;
		expect(h6.c.step).toBe('history');
		expect(h6.c.job).toBeNull();

		const oldHist = deferred<Awaited<ReturnType<typeof h6.api.jobs>>>();
		h6.api.jobs.mockReturnValueOnce(oldHist.promise);
		const pHist = h6.c.showHistory();
		await h6.c.openJob('job-a');
		oldHist.resolve({ items: [], next_cursor: 'old' });
		await pHist;
		expect(h6.c.step).toBe('job');
		expect(h6.c.jobsNextCursor).toBeUndefined();
	});

	it('manages submitted recovery nonce, manual retry, dismiss, malformed storage, blocked storage, and expiry', async () => {
		const h = setup();
		await review(h);
		expect(h.storage.setItem).not.toHaveBeenCalled();
		h.api.confirm.mockRejectedValueOnce(new TypeError('lost'));
		h.c.setConsent(true);
		await h.c.confirm();
		expect(h.storage.getItem(key)).toBe(nonce);
		expect(h.c.confirmationUncertain).toBe(true);
		h.c.close();
		await open(h);
		expect(h.api.confirm).toHaveBeenCalledTimes(1);
		await h.c.requestReview();
		expect(h.api.review).toHaveBeenCalledTimes(1);
		await h.c.retryConfirmation();
		expect(h.api.confirm).toHaveBeenCalledTimes(2);
		expect(h.api.confirm.mock.calls.every(([id]) => id === nonce)).toBe(true);

		const restored = setup(nonce);
		await open(restored);
		expect(restored.c.recoveryReviewId).toBe(nonce);
		expect(restored.api.confirm).not.toHaveBeenCalled();
		restored.c.dismissRecovery();
		expect(restored.storage.getItem(key)).toBeNull();
		expect(restored.api.cancel).not.toHaveBeenCalled();

		const malformed = setup('not-a-nonce');
		await open(malformed);
		expect(malformed.c.recoveryReviewId).toBeNull();

		const expired = setup();
		expired.api.review.mockResolvedValue(
			makeReview({ expires_at: '2000-01-01T00:00:00Z', proposals: [] }),
		);
		await review(expired);
		expired.c.setConsent(true);
		await expired.c.confirm();
		expect(expired.api.confirm).not.toHaveBeenCalled();
		expect(expired.storage.setItem).not.toHaveBeenCalled();
		expect(expired.c.errorCode).toBe('SYNC_REVIEW_EXPIRED');

		const blocked = setup();
		blocked.storage.setItem.mockImplementation(() => {
			throw new Error('blocked');
		});
		blocked.storage.getItem.mockImplementation(() => {
			throw new Error('blocked');
		});
		await review(blocked);
		blocked.api.confirm.mockRejectedValueOnce(new TypeError('lost'));
		blocked.c.setConsent(true);
		await blocked.c.confirm();
		expect(blocked.c.recoveryReviewId).toBe(nonce);
		blocked.c.close();
		await open(blocked);
		expect(blocked.c.recoveryReviewId).toBe(nonce);
		await blocked.c.retryConfirmation();
		expect(blocked.api.confirm).toHaveBeenCalledTimes(2);
		expect(blocked.c.recoveryReviewId).toBeNull();
	});

	it.each([
		'SYNC_STALE',
		'SYNC_PROTECTED',
		'AUTH_UNAUTHORIZED',
		'SYNC_REVIEW_PRINCIPAL',
		'SYNC_DISABLED',
	])('retains recovery on nondefinitive %s error', async (code) => {
		const h = setup(nonce);
		h.api.confirm.mockRejectedValue(new ApiError('private', code));
		await open(h);
		await h.c.retryConfirmation();
		expect(h.c.errorCode).toBe(code);
		expect(h.storage.getItem(key)).toBe(nonce);
	});

	it('clears recovery on definitive SYNC_REVIEW_EXPIRED and handles expired confirmation safely across sessions', async () => {
		const h1 = setup(nonce);
		h1.api.confirm.mockRejectedValue(new ApiError('expired', 'SYNC_REVIEW_EXPIRED'));
		await open(h1);
		await h1.c.retryConfirmation();
		expect(h1.storage.getItem(key)).toBeNull();
		expect(h1.c.recoveryReviewId).toBeNull();

		const h2 = setup();
		await review(h2);
		h2.c.setConsent(true);
		h2.api.confirm.mockRejectedValueOnce(new ApiError('expired', 'SYNC_REVIEW_EXPIRED'));
		h2.api.status.mockResolvedValue({
			...(await h2.api.status()),
			artifact_digest: 'changed-elsewhere',
		});
		await h2.c.confirm();
		await Promise.resolve();
		expect(h2.c.review).toBeNull();
		expect(h2.c.consent).toBe(false);
		expect(h2.c.choices).toEqual({});
		expect(h2.c.step).toBe('choose');
		expect(h2.c.recoveryReviewId).toBeNull();
		expect(h2.c.info?.artifact_digest).toBe('changed-elsewhere');
		await h2.c.confirm();
		expect(h2.api.confirm).toHaveBeenCalledTimes(1);

		const h3 = setup();
		await review(h3);
		h3.c.setConsent(true);
		const d = deferred<ActressNameSyncJob>();
		h3.api.confirm.mockReturnValueOnce(d.promise);
		const pending = h3.c.confirm();
		h3.c.close();
		await open(h3);
		h3.c.dismissRecovery();
		await h3.c.searchSources();
		h3.c.chooseSource(source);
		d.reject(new ApiError('expired', 'SYNC_REVIEW_EXPIRED'));
		await pending;
		expect(h3.c.choices[17]?.source_key).toBe(source.source_key);
		expect(h3.c.errorCode).toBe('');
		expect(h3.api.reload).not.toHaveBeenCalled();
	});

	it('handles cancellation confirmation/locking/failures, active job polling, and source/history/task pagination', async () => {
		const h = setup();
		h.api.job.mockResolvedValue({ ...job, status: 'running', counts: { applied: 1, pending: 1 } });
		await open(h);
		await h.c.openJob('job-a');
		await h.c.confirmCancel();
		expect(h.api.cancel).not.toHaveBeenCalled();
		h.c.requestCancel();
		h.c.dismissCancel();
		await h.c.confirmCancel();
		expect(h.api.cancel).not.toHaveBeenCalled();

		h.c.requestCancel();
		const cancelReq = deferred<ActressNameSyncJob>();
		h.api.cancel.mockReturnValueOnce(cancelReq.promise);
		const pFail = h.c.confirmCancel();
		await h.c.confirmCancel();
		expect(h.api.cancel).toHaveBeenCalledTimes(1);
		cancelReq.reject(new ApiError('failed', 'SYNC_CONFLICT'));
		await pFail;
		expect(h.c.tasks[0].status).toBe('applied');
		expect(h.c.errorCode).toBe('SYNC_CONFLICT');
		expect(h.c.cancelConfirmOpen).toBe(true);
		expect(h.c.busy).toBeNull();

		h.api.job.mockResolvedValue({
			...job,
			status: 'cancelled',
			cancelled: true,
			counts: { applied: 1, cancelled: 1 },
		});
		await h.c.confirmCancel();
		expect(h.api.cancel).toHaveBeenCalledTimes(2);
		expect(h.c.job?.counts).toEqual({ applied: 1, cancelled: 1 });
		h.c.requestCancel();
		expect(h.c.cancelConfirmOpen).toBe(false);
		h.c.close();
		await h.c.confirmCancel();
		expect(h.api.cancel).toHaveBeenCalledTimes(2);

		vi.useFakeTimers();
		const poller = setup();
		poller.api.job.mockResolvedValue({ ...job, status: 'running' });
		await open(poller);
		await poller.c.openJob('job-a');
		await vi.advanceTimersByTimeAsync(2001);
		expect(poller.api.job).toHaveBeenCalledTimes(2);
		poller.c.close();
		await vi.advanceTimersByTimeAsync(10000);
		expect(poller.api.job).toHaveBeenCalledTimes(2);
		vi.useRealTimers();

		const pag = setup();
		await open(pag);
		pag.api.sources.mockResolvedValueOnce({
			items: [source],
			next_offset: 20,
			artifact_digest: 'digest',
		});
		await pag.c.searchSources();
		pag.api.sources.mockRejectedValueOnce(new Error('lost'));
		await pag.c.moreSources();
		expect(pag.c.sourceHasPrevious).toBe(false);
		pag.api.sources.mockResolvedValueOnce({
			items: [{ ...source, source_id: '2' }],
			next_offset: null,
			artifact_digest: 'digest',
		});
		await pag.c.moreSources();
		expect(pag.c.sourceHasPrevious).toBe(true);
		expect(pag.api.sources.mock.lastCall?.[0]).toMatchObject({ offset: 20, limit: 20 });
		await pag.c.previousSources();
		expect(pag.api.sources.mock.lastCall?.[0]).toMatchObject({ offset: 0 });

		pag.api.jobs.mockResolvedValueOnce({ items: [job], next_cursor: 'opaque/+=' });
		await pag.c.showHistory();
		pag.api.jobs.mockRejectedValueOnce(new Error('lost'));
		await pag.c.moreJobs();
		expect(pag.c.historyHasPrevious).toBe(false);
		expect(pag.c.jobsNextCursor).toBe('opaque/+=');
		await pag.c.moreJobs();
		expect(pag.api.jobs.mock.lastCall?.[0]).toEqual({ cursor: 'opaque/+=', limit: 20 });
		expect(pag.c.historyHasPrevious).toBe(true);
		await pag.c.previousJobs();
		expect(pag.api.jobs.mock.lastCall?.[0]).toEqual({ cursor: '', limit: 20 });

		pag.api.tasks.mockResolvedValueOnce({ items: [], next_offset: 50 });
		await pag.c.openJob('job-a');
		const tReq = deferred<Awaited<ReturnType<typeof pag.api.tasks>>>();
		pag.api.tasks.mockReturnValueOnce(tReq.promise);
		const pt = pag.c.moreTasks();
		await pag.c.moreTasks();
		await flush();
		expect(pag.api.tasks).toHaveBeenCalledTimes(2);
		tReq.resolve({ items: [], next_offset: null });
		await pt;
		expect(pag.c.taskOffset).toBe(50);
		await pag.c.moreTasks();
		expect(pag.api.tasks).toHaveBeenCalledTimes(2);
	});
});

describe('explicit evidence reload', () => {
	it('pins digest, preserves same-digest consent, clears changed-generation state, and guards reload races/failures', async () => {
		const h = setup();
		await review(h);
		expect(h.api.sources.mock.lastCall?.[0]).toMatchObject({ artifact_digest: 'digest' });
		expect(h.api.review.mock.lastCall?.[2]).toBe('digest');
		expect(h.api.reload).not.toHaveBeenCalled();

		h.c.setConsent(true);
		await h.c.reloadEvidence();
		expect(h.c.reloadResult).toBe('unchanged');
		expect(h.c.review?.review_id).toBe(nonce);
		expect(h.c.consent).toBe(true);
		expect(h.api.confirm).not.toHaveBeenCalled();

		const relReq = deferred<Awaited<ReturnType<typeof h.api.reload>>>();
		h.api.reload.mockReturnValueOnce(relReq.promise);
		const pRel = h.c.reloadEvidence();
		await h.c.reloadEvidence();
		await h.c.requestReview();
		await h.c.confirm();
		h.c.backToChoices();
		expect(h.api.reload).toHaveBeenCalledTimes(2);
		expect(h.c.step).toBe('review');
		relReq.reject(new ApiError('raw path omitted', 'SYNC_RELOAD_FAILED'));
		await pRel;
		expect(h.c.errorCode).toBe('SYNC_RELOAD_FAILED');
		expect(h.c.review?.review_id).toBe(nonce);
		expect(h.c.consent).toBe(true);

		h.api.reload.mockResolvedValue({ ...(await h.api.status()), artifact_digest: 'new' });
		await h.c.reloadEvidence();
		expect(h.c.reloadResult).toBe('changed');
		expect(h.c.errorCode).toBe('');
		expect(h.c.info?.artifact_digest).toBe('new');
		expect(h.c.review).toBeNull();
		expect(h.c.consent).toBe(false);
		expect(h.c.choices).toEqual({});
		expect(h.c.sourceItems).toEqual([]);
		expect(h.c.actors.map((a) => a.id)).toEqual([17]);
		expect(h.c.step).toBe('choose');

		const hClose = setup();
		await review(hClose);
		const closeRel = deferred<Awaited<ReturnType<typeof hClose.api.reload>>>();
		hClose.api.reload.mockReturnValueOnce(closeRel.promise);
		const pClose = hClose.c.reloadEvidence();
		hClose.c.close();
		expect(hClose.api.reload.mock.lastCall?.[0]?.aborted).toBe(true);
		await open(hClose);
		closeRel.resolve({ ...(await hClose.api.status()), artifact_digest: 'old-result' });
		await pClose;
		expect(hClose.c.info?.artifact_digest).toBe('digest');
		expect(hClose.c.reloadResult).toBe('');

		const hDisc = setup();
		await open(hDisc);
		const dSrc = deferred<Awaited<ReturnType<typeof hDisc.api.sources>>>();
		hDisc.api.sources.mockReturnValueOnce(dSrc.promise);
		const pDisc = hDisc.c.searchSources();
		hDisc.api.reload.mockResolvedValue({ ...(await hDisc.api.status()), artifact_digest: 'new' });
		await hDisc.c.reloadEvidence();
		expect(hDisc.api.sources.mock.lastCall?.[1]?.aborted).toBe(true);
		dSrc.resolve({ items: [source], next_offset: 20, artifact_digest: 'digest' });
		await pDisc;
		expect(hDisc.c.sourceItems).toEqual([]);
		expect(hDisc.c.sourceNextOffset).toBeNull();
	});

	it('handles status digest change, stale preconditions, digest mismatch, and preserves history/recovery on reload', async () => {
		const h1 = setup();
		await choose(h1);
		const revReq = deferred<Awaited<ReturnType<typeof h1.api.review>>>();
		h1.api.review.mockReturnValueOnce(revReq.promise);
		const pRev = h1.c.requestReview();
		h1.api.status.mockResolvedValue({ ...(await h1.api.status()), artifact_digest: 'new' });
		await h1.c.loadInfo();
		expect(h1.api.review.mock.lastCall?.[1]?.aborted).toBe(true);
		revReq.resolve(makeReview({ proposals: [] }));
		await pRev;
		expect(h1.c.review).toBeNull();
		expect(h1.c.info?.max_age_seconds).toBe(3600);
		expect(h1.c.info?.restart_required_for_config_changes).toBe(true);

		const h2 = setup();
		await choose(h2);
		h2.api.review.mockRejectedValue(new ApiError('changed', 'SYNC_STALE_GENERATION'));
		await h2.c.requestReview();
		expect(h2.c.choices).toEqual({});
		expect(h2.c.review).toBeNull();
		expect(h2.api.status).toHaveBeenCalledTimes(2);
		expect(h2.api.reload).not.toHaveBeenCalled();

		const h3 = setup();
		await open(h3);
		h3.api.sources.mockResolvedValueOnce({
			items: [source],
			next_offset: null,
			artifact_digest: 'other',
		});
		await h3.c.searchSources();
		expect(h3.c.sourceItems).toEqual([]);
		await choose(h3);
		h3.api.review.mockResolvedValue(makeReview({ artifact_digest: 'other', proposals: [] }));
		await h3.c.requestReview();
		expect(h3.c.review).toBeNull();
		expect(h3.c.choices).toEqual({});

		const h4 = setup(nonce);
		await open(h4);
		await h4.c.openJob(job.id);
		h4.api.reload.mockResolvedValue({ ...(await h4.api.status()), artifact_digest: 'new' });
		await h4.c.reloadEvidence();
		expect(h4.c.step).toBe('job');
		expect(h4.c.job?.snapshot_digest).toBe(job.snapshot_digest);
		expect(h4.c.tasks).toHaveLength(1);
		expect(h4.c.recoveryReviewId).toBe(nonce);
		await h4.c.retryConfirmation();
		expect(h4.api.confirm).toHaveBeenCalledExactlyOnceWith(nonce, expect.any(AbortSignal));
	});
});
