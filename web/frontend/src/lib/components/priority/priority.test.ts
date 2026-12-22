import { describe, it, expect } from 'vitest';
import {
	getGlobalPriority,
	getFieldPriority,
	isFieldOverridden,
	getFieldStatus,
	buildFieldPriorityOverride,
	applyEnabledReorderToFull,
	SKIP_SENTINEL,
	isSkipSentinel,
} from './priority';
import type { SettingsConfig, ScraperSettings } from '$lib/api/types';

const makeConfig = (
	global: string[] = [],
	fields: Record<string, readonly string[] | null | undefined> = {},
	disabled: string[] = [],
): SettingsConfig =>
	({
		scrapers: {
			priority: global,
			...Object.fromEntries(disabled.map((name) => [name, { enabled: false }])),
		},
		metadata: { priority: fields },
	}) as unknown as SettingsConfig;

const base = ['r18dev', 'dmm'];

describe('priority helpers', () => {
	it.each([
		['list', makeConfig(base), base],
		['empty', makeConfig(), []],
		['undefined', undefined, []],
		['null', null, []],
	])('getGlobalPriority (%s)', (_name, config, want) => {
		expect(getGlobalPriority(config)).toEqual(want);
	});

	it.each([
		['undefined inherits', undefined, base, false, 'inherited'],
		['skip sentinel', [SKIP_SENTINEL], [SKIP_SENTINEL], true, 'skipped'],
		['empty legacy inherits', [], base, false, 'inherited'],
		['null inherits', null, base, false, 'inherited'],
		['exclusive override', ['tokyohot'], ['tokyohot'], true, 'custom'],
		['equals global inherits', base, base, false, 'inherited'],
	] as const)('field priority/override/status: %s', (_name, field, wantPrio, wantOvr, wantSt) => {
		const config = makeConfig(base, field === undefined ? {} : { series: field });
		expect(getFieldPriority(config, 'series')).toEqual(wantPrio);
		expect(isFieldOverridden(config, 'series')).toBe(wantOvr);
		expect(getFieldStatus(config, 'series')).toBe(wantSt);
	});

	it.each([
		[[SKIP_SENTINEL], true],
		[[], false],
		[['tokyohot'], false],
		[base, false],
		[[SKIP_SENTINEL, 'r18dev'], false],
	])('isSkipSentinel(%j) -> %s', (input, want) => {
		expect(isSkipSentinel(input)).toBe(want);
	});

	it.each([
		['stores exclusive override', base, {}, ['tokyohot'], true, ['tokyohot']],
		['preserves sibling overrides', base, { genre: ['dmm'] }, ['tokyohot'], true, ['tokyohot']],
		['deletes global-equal key', base, {}, base, false, undefined],
		['stores skip sentinel for empty override', base, {}, [], true, [SKIP_SENTINEL]],
		['stores skip sentinel when global empty', [], {}, [], true, [SKIP_SENTINEL]],
	])('buildFieldPriorityOverride: %s', (_name, global, fields, nextVal, present, want) => {
		const config = makeConfig(global, fields);
		const snapshot = JSON.parse(JSON.stringify(config.metadata.priority));
		const next = buildFieldPriorityOverride(config, 'series', nextVal);
		expect('series' in next).toBe(present);
		expect(next.series).toEqual(want);
		if ('genre' in fields) expect(next.genre).toEqual(fields.genre);
		expect(JSON.parse(JSON.stringify(config.metadata.priority))).toEqual(snapshot);
	});

	it.each([
		[
			'appends disabled',
			['r18dev', 'dmm', 'javbus'],
			['dmm', 'r18dev'],
			['dmm', 'r18dev', 'javbus'],
		],
		[
			'preserves multiple disabled order',
			['r18dev', 'dmm', 'javbus', 'javdb'],
			['dmm', 'r18dev'],
			['dmm', 'r18dev', 'javbus', 'javdb'],
		],
		['plain reorder', base, ['dmm', 'r18dev'], ['dmm', 'r18dev']],
		[
			'never drops any scraper',
			['r18dev', 'dmm', 'javbus', 'javdb', 'jav321'],
			['dmm', 'r18dev'],
			['dmm', 'r18dev', 'javbus', 'javdb', 'jav321'],
		],
		[
			'filters stale ids',
			['r18dev', 'dmm', 'javbus'],
			['dmm', 'GHOST_STALE_ID', 'r18dev'],
			['dmm', 'r18dev', 'javbus'],
		],
	])('applyEnabledReorderToFull: %s', (_name, full, reordered, want) => {
		const result = applyEnabledReorderToFull(full, reordered);
		expect(result).toEqual(want);
		expect(result).toHaveLength(full.length);
		for (const name of full) expect(result).toContain(name);
	});
});

describe('priority: editor data flow preserves disabled scrapers through reorder + save', () => {
	const enabledView = (config: SettingsConfig, priority: string[]) =>
		priority.filter(
			(name) => (config.scrapers?.[name] as ScraperSettings | undefined)?.enabled !== false,
		);

	it.each([
		{
			name: 'custom field reorder keeps disabled',
			fields: { series: ['tokyohot'] },
			mergeGlobal: true,
			reorder: true,
			wantCheck: (saved: Record<string, string[]>) => expect(saved.series).toContain('javbus'),
		},
		{
			name: 'inherited unchanged deletes key',
			fields: {},
			mergeGlobal: false,
			reorder: false,
			wantCheck: (saved: Record<string, string[]>) => {
				expect('series' in saved).toBe(false);
				expect(saved.series).toBeUndefined();
			},
		},
		{
			name: 'inherited reorder keeps disabled',
			fields: {},
			mergeGlobal: false,
			reorder: true,
			wantCheck: (saved: Record<string, string[]>) =>
				expect(saved.series).toEqual(['dmm', 'r18dev', 'javbus']),
		},
	])('$name', ({ fields, mergeGlobal, reorder, wantCheck }) => {
		const config = makeConfig(['r18dev', 'dmm', 'javbus'], fields, ['javbus']);
		let editing = [...getFieldPriority(config, 'series')];
		if (mergeGlobal) {
			editing = [...editing, ...getGlobalPriority(config)];
			expect(editing).toContain('javbus');
		}
		if (reorder) {
			editing = applyEnabledReorderToFull(editing, [...enabledView(config, editing)].reverse());
		}
		wantCheck(buildFieldPriorityOverride(config, 'series', editing));
	});
});
