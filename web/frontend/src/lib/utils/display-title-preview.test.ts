import { describe, it, expect } from 'vitest';
import creditSelectionFixture from '../../../../../internal/api/contracts/testdata/display_title_credit_selection.json';
import { buildDisplayTitlePreviewSignature as sig } from './display-title-preview';
import { rebaseOverlayOntoMovie } from '../../routes/review/[jobId]/stores/save-helpers';
import type { Actress, Movie, MovieCredit } from '$lib/api/types';

const actress = (over: Partial<Actress> = {}): Actress => ({
	id: 7,
	dmm_id: 12,
	first_name: 'Yui',
	last_name: 'Hatano',
	japanese_name: '波多野結衣',
	...over,
});
const credit = (over: Partial<MovieCredit> = {}): MovieCredit => ({
	actress_id: 7,
	credited_name: 'Yui Hatano',
	suppressed: false,
	order_index: 0,
	render_visible: true,
	...over,
});
const movie = (actresses: Actress[], credits?: MovieCredit[], extra: Partial<Movie> = {}): Movie =>
	({
		id: 'ABC-123',
		title: 'Some Title',
		actresses,
		credits,
		genres: [],
		poster_url: 'https://cdn.example/p.jpg',
		...extra,
	}) as Movie;

describe('manual actress order', () => {
	const first = actress({ id: 1 });
	const second = actress({ id: 2 });
	const base = movie(
		[first, second],
		[credit({ actress_id: 1 }), credit({ actress_id: 2, order_index: 1 })],
	);

	it('refreshes the title for a proposed order, reset and saved ranks', () => {
		const manual = { ...base, actress_order: 'manual' as const };
		expect(sig(manual)).not.toBe(sig({ ...manual, actresses: [second, first] }));
		expect(sig(manual)).not.toBe(sig({ ...base, actress_order: 'reset' }));
		expect(sig(base)).not.toBe(
			sig({ ...base, credits: base.credits?.map((c, i) => ({ ...c, manual_order: 1 - i })) }),
		);
	});

	it('does not replay a rejected order over a concurrent save', () => {
		const before = { ...base, actress_order_version: 'before' };
		const edited = {
			...before,
			title: 'Edited',
			actresses: [second, first],
			actress_order: 'manual' as const,
		};
		const fresh = { ...base, actress_order_version: 'after' };
		expect(rebaseOverlayOntoMovie(before, edited, fresh)).toEqual({ ...fresh, title: 'Edited' });
		expect(rebaseOverlayOntoMovie(before, edited, before)).toEqual(edited);
	});
});

describe('buildDisplayTitlePreviewSignature', () => {
	const aoi = actress({ id: 9, first_name: 'Aoi', last_name: 'Sora', japanese_name: '蒼井そら' });
	const hidden = credit({ render_visible: false });
	const visible = credit({ actress_id: 9, credited_name: 'Aoi Sora' });
	const ovr = credit({ user_override: true, override_name: 'Alias A' });
	const plain = credit({ actress_id: 9, credited_name: 'Aoi Sora', order_index: 1 });

	it('invalidates after Keep catalog using real API-projected credits', () => {
		const [alias, canonical] = creditSelectionFixture;
		const actor = actress({ first_name: 'Canonical', last_name: 'Name', japanese_name: '' });
		expect(alias.rendered_title).not.toBe(canonical.rendered_title);
		expect(sig(movie([actor], canonical.credits))).not.toBe(sig(movie([actor], alias.credits)));
	});

	it('rebase after cast_version churn does not alter the preview signature', () => {
		const baseline = movie([actress({ thumb_url: '' })], undefined, { cast_version: 'vA' });
		const fresh = movie([actress({ thumb_url: 'https://cdn.example/t.jpg' })], undefined, {
			cast_version: 'vB',
		});
		const rebased = rebaseOverlayOntoMovie(baseline, { ...baseline }, fresh);
		expect(rebased.actresses?.[0]?.thumb_url).toBe('https://cdn.example/t.jpg');
		expect(sig(rebased)).toBe(sig(baseline));
	});

	it.each([
		[
			'ignores canonical selection on hidden credits',
			movie([], [credit({ render_visible: false, display_force_canonical: false })]),
			movie([], [credit({ render_visible: false, display_force_canonical: true })]),
			true,
		],
		[
			'stable on volatile actress fields',
			movie([actress({ thumb_url: '', origin: 'scrape', name_key: '', aliases: '' })]),
			movie([
				actress({
					thumb_url: 'https://cdn.example/t.jpg',
					origin: 'identity',
					name_key: 'hatano yui',
					aliases: 'Y.H.',
				}),
			]),
			true,
		],
		[
			'stable on verified flip',
			movie([actress({ verified: false })]),
			movie([actress({ verified: true })]),
			true,
		],
		[
			'stable on dmm_id assignment',
			movie([actress({ dmm_id: 0 })]),
			movie([actress({ dmm_id: 999 })]),
			true,
		],
		[
			'stable on poster_url churn',
			movie([actress()]),
			movie([actress()], undefined, { poster_url: 'https://cdn.example/new.jpg' }),
			true,
		],
		[
			'ignores movie.actresses churn with credits',
			movie([actress()], [credit()]),
			movie([actress(), actress({ id: 9, first_name: 'Appended' })], [credit()]),
			true,
		],
		[
			'changes when credit-referenced canonical name changes',
			movie([actress()], [credit()]),
			movie([actress({ first_name: 'Aoi' })], [credit()]),
			false,
		],
		[
			'stable when unreferenced actress name changes',
			movie(
				[actress(), actress({ id: 99, first_name: 'Aoi', last_name: 'Sora', japanese_name: '' })],
				[credit()],
			),
			movie(
				[
					actress(),
					actress({ id: 99, first_name: 'Renamed', last_name: 'Sora', japanese_name: '' }),
				],
				[credit()],
			),
			true,
		],
		[
			'stable when hidden credit churns actress_id',
			movie([], [credit({ render_visible: false, actress_id: 7 })]),
			movie([], [credit({ render_visible: false, actress_id: 42 })]),
			true,
		],
		[
			'changes when visible credit churns actress_id',
			movie([], [credit({ actress_id: 7 })]),
			movie([], [credit({ actress_id: 42 })]),
			false,
		],
		['hidden markers pad slots', movie([], [visible, hidden]), movie([], [hidden, visible]), false],
		[
			'stable when hidden credit actress churns',
			movie([actress()], [hidden]),
			movie([actress({ first_name: 'Aoi' })], [hidden]),
			true,
		],
		['changes on render_visible toggle', movie([], [hidden]), movie([], [credit()]), false],
		[
			'stable when invisible credit churns name/order',
			movie([], [hidden]),
			movie([], [credit({ render_visible: false, credited_name: 'Renamed', order_index: 5 })]),
			true,
		],
		[
			'locally suppressed credit is invisible',
			movie([], [credit()]),
			movie([], [credit({ suppressed: true })]),
			false,
		],
		[
			'changes when user_override toggles',
			movie([], [credit({ override_name: 'Alias', user_override: false })]),
			movie([], [credit({ override_name: 'Alias', user_override: true })]),
			false,
		],
		[
			'stable when override credit actress name changes',
			movie([actress()], [ovr]),
			movie([actress({ first_name: 'Aoi', last_name: 'Sora', japanese_name: '蒼井そら' })], [ovr]),
			true,
		],
		[
			'blank override lets canonical churn through',
			movie([actress()], [credit({ user_override: true, override_name: '   ' })]),
			movie(
				[actress({ first_name: 'Aoi' })],
				[credit({ user_override: true, override_name: '   ' })],
			),
			false,
		],
		[
			'override credit slot stays positional (override actress churn)',
			movie([actress(), aoi], [ovr, plain]),
			movie([actress({ first_name: 'Renamed' }), aoi], [ovr, plain]),
			true,
		],
		[
			'override credit slot stays positional (sibling actress churn)',
			movie([actress(), aoi], [ovr, plain]),
			movie([actress(), { ...aoi, first_name: 'Yui' }], [ovr, plain]),
			false,
		],
		[
			'changes when visible credit token changes',
			movie([], [credit()]),
			movie([], [credit({ override_name: 'Alias' })]),
			false,
		],
		[
			'changes when actress display name changes (creditless)',
			movie([actress()]),
			movie([actress({ first_name: 'Aoi' })]),
			false,
		],
		[
			'changes when actress order changes (creditless)',
			movie([actress(), aoi]),
			movie([aoi, actress()]),
			false,
		],
		[
			'changes when scalar template input changes',
			movie([actress()]),
			movie([actress()], undefined, { title: 'Different Title' }),
			false,
		],
	])('%s', (_name, a, b, equal) => {
		if (equal) expect(sig(b)).toBe(sig(a));
		else expect(sig(b)).not.toBe(sig(a));
	});
});
