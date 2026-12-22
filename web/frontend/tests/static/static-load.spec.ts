import { expect, test, type Page } from '@playwright/test';

async function checkHardLoad(page: Page, path: string, heading: string, signal: string) {
	const login = await page.request.post('/api/v1/auth/login', {
		data: { username: 'admin', password: 'adminpassword123' },
	});
	expect(login.ok()).toBeTruthy();
	const dataRequests: string[] = [];
	page.on('request', (req) => {
		if (req.url().includes('__data.json')) dataRequests.push(req.url());
	});
	const postMount = page.waitForResponse((r) => r.url().includes(signal));
	const response = await page.goto(path);
	expect(response).not.toBeNull();
	expect(response!.ok()).toBeTruthy();
	await expect(page.getByRole('heading', { name: heading })).toBeVisible();
	await postMount;
	await expect(page.getByText('The requested resource does not exist')).toHaveCount(0);
	expect(dataRequests).toEqual([]);
}

for (const [path, heading, signal] of [
	['/', 'Javinizer Control Center', '/api/v1/history/stats'],
	['/actresses', 'Actress Database', '/api/v1/config'],
] as const) {
	test(`hard load of ${path} renders ${path === '/' ? 'the dashboard' : 'the route'} without __data.json requests`, async ({
		page,
	}) => {
		await checkHardLoad(page, path, heading, signal);
	});
}
