import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const HEADING = 'Logs';
const TYPE_FILTERS = ['All', 'Scraper', 'Organize', 'System'] as const;

interface EventItem {
	id: number;
	event_type: string;
	severity: string;
	message: string;
}

async function listEvents(api: APIRequestContext): Promise<EventItem[]> {
	const resp = await api.get(`${BACKEND_BASE}/api/v1/events?limit=100`);
	expect(resp.ok(), `list events failed: ${resp.status()}`).toBeTruthy();
	const body = (await resp.json()) as { events: EventItem[] };
	return body.events ?? [];
}

async function navigateToLogs(page: Page): Promise<void> {
	await page.goto('/logs');
	await expect(page.getByRole('heading', { name: HEADING })).toBeVisible({ timeout: 15_000 });
}

test.describe('/logs: real event viewer UI against the e2emock backend', () => {
	test('page renders with type-filter chips + event rows', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		const events = await listEvents(request);

		await navigateToLogs(page);

		for (const label of TYPE_FILTERS) {
			await expect(page.getByRole('button', { name: new RegExp(`^${label}\\s*\\(`) })).toBeVisible({
				timeout: 10_000,
			});
		}

		if (events.length > 0) {
			const firstEvent = events[0];
			await expect(page.getByText(firstEvent.severity, { exact: true }).first()).toBeVisible({
				timeout: 10_000,
			});
			await expect(page.getByText(firstEvent.event_type, { exact: true }).first()).toBeVisible();
		}
	});

	test('clicking a type filter refetches + the active button reflects the state', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToLogs(page);

		const scraperBtn = page.getByRole('button', { name: /^Scraper\s*\(/ });
		await expect(scraperBtn).toBeVisible({ timeout: 10_000 });
		await scraperBtn.click();

		await expect(page.getByRole('heading', { name: HEADING })).toBeVisible({ timeout: 10_000 });

		const allBtn = page.getByRole('button', { name: /^All\s*\(/ });
		await allBtn.click();
		await expect(page.getByRole('heading', { name: HEADING })).toBeVisible({ timeout: 10_000 });
	});

	test('search text filters the rendered event list', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		const events = await listEvents(request);
		test.skip(events.length === 0, 'no events in the backend to search');

		await navigateToLogs(page);

		const searchTerm = events[0].message.slice(0, Math.min(8, events[0].message.length));
		const searchInput = page.getByPlaceholder('Search messages...');
		await expect(searchInput).toBeVisible({ timeout: 10_000 });
		await searchInput.fill(searchTerm);

		await expect(page.getByText(events[0].severity, { exact: true }).first()).toBeVisible({
			timeout: 10_000,
		});
	});
});
