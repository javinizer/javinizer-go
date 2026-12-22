import * as m from '$lib/paraglide/messages';

export function formatSourceLabel(rawSource: string | undefined): string | null {
	const source = rawSource?.trim();
	if (!source) return null;
	const normalized = source.toLowerCase();
	if (normalized === 'nfo') return m.common_source_via_nfo();
	if (normalized === 'merged') return m.common_source_via_merged();
	if (normalized === 'empty') return m.common_source_empty();
	return m.common_source_via({ source });
}
