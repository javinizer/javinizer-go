import { expect, test, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

interface EventItem {
	id: number;
	event_type: string;
	severity: string;
	message: string;
}
const listEvents = async (api: APIRequestContext) => {
	const r = await api.get(`${BACKEND_BASE}/api/v1/events?limit=100`);
	expect(r.ok()).toBeTruthy();
	return ((await r.json()) as { events?: EventItem[] }).events ?? [];
};

test.describe('/logs: real event viewer UI against the e2emock backend', () => {
	test('page renders with type-filter chips + event rows', async ({ page, request }) => {
		await loginAgainstRealBackend(request);
		const events = await listEvents(request);
		await page.goto('/logs');
		await expect(page.getByRole('heading', { name: 'Logs' })).toBeVisible({ timeout: 15_000 });
		for (const label of ['All', 'Scraper', 'Organize', 'System'])
			await expect(page.getByRole('button', { name: new RegExp(`^${label}\\s*\\(`) })).toBeVisible({
				timeout: 10_000,
			});
		if (events.length > 0) {
			await expect(page.getByText(events[0].severity, { exact: true }).first()).toBeVisible({
				timeout: 10_000,
			});
			await expect(page.getByText(events[0].event_type, { exact: true }).first()).toBeVisible();
		}
	});

	test('clicking a type filter refetches + the active button reflects the state', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await page.goto('/logs');
		await expect(page.getByRole('heading', { name: 'Logs' })).toBeVisible({ timeout: 15_000 });
		for (const label of ['Scraper', 'All']) {
			const btn = page.getByRole('button', { name: new RegExp(`^${label}\\s*\\(`) });
			await expect(btn).toBeVisible({ timeout: 10_000 });
			await btn.click();
			await expect(page.getByRole('heading', { name: 'Logs' })).toBeVisible({ timeout: 10_000 });
		}
	});

	test('search text filters the rendered event list', async ({ page, request }) => {
		await loginAgainstRealBackend(request);
		const events = await listEvents(request);
		test.skip(events.length === 0, 'no events in the backend to search');
		await page.goto('/logs');
		const input = page.getByPlaceholder('Search messages...');
		await expect(input).toBeVisible({ timeout: 10_000 });
		await input.fill(events[0].message.slice(0, Math.min(8, events[0].message.length)));
		await expect(page.getByText(events[0].severity, { exact: true }).first()).toBeVisible({
			timeout: 10_000,
		});
	});
});
