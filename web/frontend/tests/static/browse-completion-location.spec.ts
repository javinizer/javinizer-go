import { test } from '@playwright/test';
import { runCompletionLocationScenario } from './completion-location';

for (const navigation of ['child', 'sibling-up', 'sibling-typed'] as const) {
	for (const operation of ['leave-in-place', 'organize'] as const) {
		test(`${navigation} / ${operation}: automatic completed-apply redirect preserves the last source through Back and reload`, async ({
			page,
		}, testInfo) => {
			test.setTimeout(120_000);
			await runCompletionLocationScenario(page, testInfo, { navigation, operation });
		});
	}
}
