import { test } from '@playwright/test';
import { runCompletionLocationScenario } from './completion-location';

for (const operation of ['leave-in-place', 'organize'] as const) {
	test(`Jobs / ${operation}: automatic completed-apply redirect restores this job source instead of another Browse location`, async ({
		page,
	}, testInfo) => {
		test.setTimeout(120_000);
		await runCompletionLocationScenario(page, testInfo, {
			navigation: 'sibling-typed',
			operation,
			viaJobs: true,
		});
	});
}
