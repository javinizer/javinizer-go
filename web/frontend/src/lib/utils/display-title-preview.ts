import type { Movie, MovieCredit } from '$lib/api/types';

export function buildDisplayTitlePreviewSignature(movie: Movie): string {
	const credits = movie.credits ?? [];
	const creditTokens = credits.map((c) => creditRenderToken(c));
	const includeActresses = credits.length === 0 || !!movie.actress_order;
	return JSON.stringify({
		id: movie.id,
		code: movie.code,
		title: movie.title,
		original_title: movie.original_title,
		description: movie.description,
		actress_order: movie.actress_order,
		actresses: includeActresses
			? (movie.actresses ?? []).map((a) => [
					a.id ?? 0,
					a.first_name ?? '',
					a.last_name ?? '',
					a.japanese_name ?? '',
				])
			: null,
		referencedActresses: includeActresses ? null : referencedActressTokens(movie, credits),
		credits: creditTokens,
		genres: movie.genres,
		runtime: movie.runtime,
		release_year: movie.release_year,
		release_date: movie.release_date,
		director: movie.director,
		maker: movie.maker,
		label: movie.label,
		series: movie.series,
		rating_score: movie.rating_score,
		cover_url: movie.cover_url,
		trailer_url: movie.trailer_url,
		original_filename: movie.original_filename,
	});
}

function referencedActressTokens(movie: Movie, credits: MovieCredit[]): unknown[] {
	const actresses = movie.actresses ?? [];
	return credits
		.filter((c) => (c.render_visible ?? true) && !(c.suppressed ?? false))
		.map((c) => {
			if (c.user_override && (c.override_name ?? '').trim() !== '') {
				return [c.actress_id ?? 0];
			}
			const a = actresses.find((x) => (x.id ?? 0) === (c.actress_id ?? 0));
			return [c.actress_id ?? 0, a?.first_name ?? '', a?.last_name ?? '', a?.japanese_name ?? ''];
		});
}

function creditRenderToken(c: MovieCredit): unknown[] {
	const visible = (c.render_visible ?? true) && !(c.suppressed ?? false);
	if (!visible) {
		return ['hidden'];
	}
	return [
		c.actress_id ?? 0,
		c.credited_name ?? '',
		c.credited_japanese_name ?? '',
		c.override_name ?? '',
		c.order_index ?? 0,
		c.manual_order ?? null,
		c.order_pinned ?? false,
		c.display_force_canonical ?? false,
		c.user_override ?? false,
	];
}
