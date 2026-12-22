import { describe, it, expect } from 'vitest';
import {
	buildManualScrapeRequest,
	classifyInput,
	mergeManualInputs,
	type ManualScrapeOptions,
} from './build-manual-scrape-request';
import { defaultApplyPlan } from '$lib/apply-plan';

describe('classifyInput', () => {
	it.each([
		['', 'auto'],
		['   ', 'auto'],
		['\t\n', 'auto'],
		['https://example.com/v/123', 'manual-url'],
		['http://example.com/v/123', 'manual-url'],
		['HTTPS://example.com/v/123', 'manual-url'],
		['IPX-123', 'manual-id'],
		['abc-001', 'manual-id'],
		['ABC-?123', 'manual-id'],
	])('%j -> %s', (input, want) => {
		expect(classifyInput(input)).toBe(want);
	});
});

describe('mergeManualInputs', () => {
	it.each([
		[
			'keeps present files and drops removed',
			{ '/a.mp4': 'IPX-1', '/b.mp4': 'IPX-2', '/c.mp4': 'IPX-3' },
			['/a.mp4', '/b.mp4', '/d.mp4'],
			{ '/a.mp4': 'IPX-1', '/b.mp4': 'IPX-2' },
		],
		[
			'leaves new files unset',
			{ '/a.mp4': 'IPX-1' },
			['/a.mp4', '/new.mp4'],
			{ '/a.mp4': 'IPX-1' },
		],
		[
			'drops empty/whitespace values',
			{ '/a.mp4': 'IPX-1', '/b.mp4': '  ', '/c.mp4': '' },
			['/a.mp4', '/b.mp4', '/c.mp4'],
			{ '/a.mp4': 'IPX-1' },
		],
	])('%s', (_name, stored, files, want) => {
		expect(mergeManualInputs(stored, files)).toEqual(want);
	});
});

describe('buildManualScrapeRequest', () => {
	const opts: ManualScrapeOptions = {
		destination: '/out',
		operation_mode: 'organize',
		selected_scrapers: ['javdb', 'r18dev'],
		force: true,
		preset: 'gap-fill',
		scalar_strategy: 'prefer-scraper',
		array_strategy: 'replace',
		update: false,
	};

	it('filters blanks, trims values, builds files/manual_inputs together, and passes opts through', () => {
		const req = buildManualScrapeRequest(
			[
				{ filePath: '/a.mp4', input: '  IPX-123  ' },
				{ filePath: '/b.mp4', input: '' },
				{ filePath: '/c.mp4', input: '   ' },
				{ filePath: '/d.mp4', input: 'https://e.com/v/1' },
			],
			opts,
		);
		expect(req).toMatchObject({
			files: ['/a.mp4', '/b.mp4', '/c.mp4', '/d.mp4'],
			manual_inputs: { '/a.mp4': 'IPX-123', '/d.mp4': 'https://e.com/v/1' },
			destination: '/out',
			operation_mode: 'organize',
			selected_scrapers: ['javdb', 'r18dev'],
			force: true,
			preset: 'gap-fill',
			scalar_strategy: 'prefer-scraper',
			array_strategy: 'replace',
			update: false,
			strict: false,
		});
		for (const key of Object.keys(req.manual_inputs ?? {})) expect(req.files).toContain(key);

		const empty = buildManualScrapeRequest(
			[
				{ filePath: '/a.mp4', input: '' },
				{ filePath: '/b.mp4', input: '  ' },
			],
			opts,
		);
		expect(empty.manual_inputs).toBeUndefined();
		expect(JSON.stringify(empty)).not.toContain('manual_inputs');
		expect(buildManualScrapeRequest([], opts).files).toEqual([]);
	});

	it('preserves metadata-artwork output policies in apply_plan without legacy fields', () => {
		const plan = defaultApplyPlan('metadata-artwork');
		plan.nfo_output = 'skip';
		const req = buildManualScrapeRequest([{ filePath: '/a.mp4', input: '' }], {
			...opts,
			apply_plan: plan,
			selected_scrapers: [],
		});
		expect(req.selected_scrapers).toEqual([]);
		for (const field of [
			'operation_mode',
			'update',
			'destination',
			'preset',
			'scalar_strategy',
			'array_strategy',
		]) {
			expect(req).not.toHaveProperty(field);
		}
		expect(req.apply_plan).toMatchObject({
			video_operation: 'metadata-artwork',
			nfo_output: 'skip',
			media_policy: 'missing',
		});
	});
});

it.each([undefined, false, true])(
	'offline evidence is operation-only and serialized only for true (%s)',
	(enabled) => {
		const request = buildManualScrapeRequest([{ filePath: '/movie.mp4', input: 'ABC-001' }], {
			show_offline_evidence: enabled,
		});
		if (enabled) expect(request.show_offline_evidence).toBe(true);
		else expect(request).not.toHaveProperty('show_offline_evidence');
		expect(request).not.toHaveProperty('offline_evidence');
	},
);

it.each([undefined, '', '  ', 'prof-anime'])(
	'forwards profile_id only when non-empty (%j)',
	(profileId) => {
		const request = buildManualScrapeRequest([{ filePath: '/movie.mp4', input: 'ABC-001' }], {
			profile_id: profileId,
		});
		if (profileId && profileId.trim()) expect(request.profile_id).toBe(profileId.trim());
		else expect(request).not.toHaveProperty('profile_id');
	},
);
