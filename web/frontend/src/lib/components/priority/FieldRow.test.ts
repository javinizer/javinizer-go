import { describe, it, expect } from 'vitest';
import { render } from '@testing-library/svelte';
import type { ComponentProps } from 'svelte';
import FieldRow from './FieldRow.svelte';

type FieldRowProps = ComponentProps<typeof FieldRow>;
const makeProps = (overrides: Partial<FieldRowProps> = {}): FieldRowProps => ({
	fieldName: 'series',
	fieldLabel: 'Series',
	priority: ['r18dev', 'dmm'],
	globalPriority: ['r18dev', 'dmm'],
	status: 'inherited',
	onEdit: () => {},
	onReset: () => {},
	...overrides,
});

describe('FieldRow', () => {
	it.each([
		['inherited', {}, 'bg-green-500', false, ['Inherited', 'R18.dev', '→'], []],
		[
			'custom',
			{ status: 'custom' as const, priority: ['tokyohot'] },
			'bg-orange-500',
			true,
			['Custom', 'Tokyo-Hot'],
			[],
		],
		[
			'skipped',
			{ status: 'skipped' as const, priority: ['__skip__'] },
			null,
			true,
			['Skipped', 'Suppressed (no scrapers consulted)'],
			['→', 'R18.dev'],
		],
		[
			'mgstage label',
			{ status: 'custom' as const, priority: ['mgstage'] },
			null,
			true,
			['MGStage'],
			['mgstage'],
		],
		[
			'custom empty disabled warning',
			{ status: 'custom' as const, priority: [], globalPriority: ['r18dev', 'dmm'] },
			null,
			true,
			['Custom', 'All scrapers disabled'],
			['R18.dev'],
		],
	])('%s', (_name, overrides, dotClass, hasReset, includes, excludes) => {
		const { container } = render(FieldRow, { props: makeProps(overrides) });
		if (dotClass) expect(container.querySelector('[role="img"]')?.className).toContain(dotClass);
		expect(Boolean(container.querySelector('[aria-label="Reset to global priority"]'))).toBe(
			hasReset,
		);
		for (const t of includes) expect(container.textContent).toContain(t);
		for (const t of excludes) expect(container.textContent).not.toContain(t);
	});
});
