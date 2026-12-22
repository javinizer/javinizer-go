import { createConfigQuery } from '$lib/query/queries';

export function createActressNamePrefs() {
	const configQuery = createConfigQuery();
	const firstNameOrder = $derived(configQuery.data?.output?.first_name_order ?? false);
	const japaneseNames = $derived(
		(configQuery.data?.output?.actress_language_ja ?? false) ||
			(configQuery.data?.metadata?.nfo?.actress_language_ja ?? false),
	);
	return {
		configQuery,
		get firstNameOrder() {
			return firstNameOrder;
		},
		get japaneseNames() {
			return japaneseNames;
		},
	};
}
