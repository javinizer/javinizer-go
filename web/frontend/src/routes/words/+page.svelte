<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { apiClient } from '$lib/api/client';
	import { Type } from 'lucide-svelte';
	import ReplacementRulesManager, {
		type ReplacementLabels,
		type ReplacementRuleInput,
	} from '$lib/components/ReplacementRulesManager.svelte';
	import { createWordReplacementsQuery } from '$lib/query/queries';

	const labels: ReplacementLabels = {
		title: m.words_title(),
		subtitle: m.words_subtitle(),
		exportButton: m.words_export(),
		importButton: m.words_import(),
		loadFailed: (error) => m.words_load_failed({ error }),
		addHeading: m.words_add_rule_heading(),
		originalLabel: m.words_original_label(),
		originalPlaceholder: m.words_original_ph(),
		replacementLabel: m.words_replacement_label(),
		replacementPlaceholder: m.words_replacement_ph(),
		modeLabel: m.words_mode_label(),
		modeLiteral: m.words_mode_literal(),
		modeWildcard: m.words_mode_wildcard(),
		modeBadgeWildcard: m.words_mode_badge_wildcard(),
		addButton: m.common_add(),
		bothFieldsRequired: m.words_both_fields_required(),
		bothFieldsRequiredEdit: m.words_both_fields_required_edit(),
		added: (original, replacement) => m.words_added({ original, replacement }),
		addFailed: m.words_add_failed(),
		updated: (original, replacement) => m.words_updated({ original, replacement }),
		updateFailed: m.words_update_failed(),
		removed: m.words_removed(),
		deleteFailed: m.words_delete_failed(),
		exported: (count) => m.words_exported({ count }),
		exportFailed: m.words_export_failed(),
		importComplete: (imported, skipped, errors) =>
			m.words_import_complete({ imported, skipped, errors }),
		importFailed: m.words_import_failed(),
		expectedJsonArray: m.words_expected_json_array(),
		noValidInFile: m.words_no_valid_in_file(),
		importConfirm: (count) => m.words_import_confirm({ count }),
		importDefaultsConfirm: m.words_import_defaults_confirm(),
		invalidJson: (error) => m.words_invalid_json({ error }),
		loadingReplacements: m.words_loading_replacements(),
		noneConfigured: m.words_none_configured(),
		searchPlaceholder: m.words_search_ph(),
		clearSearch: m.words_clear_search(),
		toggleSort: m.words_toggle_sort(),
		colOriginal: m.words_col_original(),
		colReplacement: m.words_col_replacement(),
		colActions: m.words_col_actions(),
		noMatchSearch: (query) => m.words_no_match_search({ query }),
		save: m.words_save(),
		cancel: m.common_cancel(),
		edit: m.words_edit(),
		delete: m.words_delete(),
		showingOf: (shown, total) => m.words_showing_of({ shown, total }),
		configuredCount: (count) => m.words_replacements_configured({ count }),
		pageOf: (current, total) => m.actresses_page_of({ current, total }),
		nextScrapeNote: m.words_next_scrape_note(),
	};

	function onCreate(input: ReplacementRuleInput) {
		return apiClient.createWordReplacement({
			original: input.original,
			replacement: input.replacement,
			match_mode: input.match_mode ?? 'literal',
		});
	}

	function onUpdate(input: ReplacementRuleInput) {
		return apiClient.updateWordReplacement({
			original: input.original,
			replacement: input.replacement,
			match_mode: input.match_mode ?? 'literal',
		});
	}

	function onDelete(id: number) {
		return apiClient.deleteWordReplacement(id);
	}

	function onExport() {
		return apiClient.exportWordReplacements();
	}

	function onImport(replacements: ReplacementRuleInput[], includeDefaults: boolean) {
		return apiClient.importWordReplacements({
			replacements,
			includeDefaults,
		});
	}
</script>

<ReplacementRulesManager
	idPrefix="word"
	pageSize={200}
	queryKey="word-replacements"
	exportFilename="word-replacements.json"
	showMatchMode={true}
	{labels}
	createListQuery={createWordReplacementsQuery}
	{onCreate}
	{onUpdate}
	{onDelete}
	{onExport}
	{onImport}
>
	{#snippet icon()}
		<Type class="h-6 w-6 text-primary" />
	{/snippet}
</ReplacementRulesManager>
