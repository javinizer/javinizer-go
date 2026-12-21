<script lang="ts">
	import { LoaderCircle, RotateCcw, X } from 'lucide-svelte';
	import type { Scraper } from '$lib/api/types';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import Modal from '$lib/components/ui/Modal.svelte';
	import ScraperSelector from '$lib/components/ScraperSelector.svelte';
	import OfflineEvidenceOption from '$lib/components/OfflineEvidenceOption.svelte';
	import * as m from '$lib/paraglide/messages';

	type ScalarStrategy = '' | 'prefer-nfo' | 'prefer-scraper' | 'preserve-existing' | 'fill-missing-only' | 'merge-arrays';

	interface Props {
		show: boolean;
		rescraping: boolean;
		rescrapeMovieId: string;
		rescrapeMovieName?: string;
		bulkMovieCount?: number;
		availableScrapers: Scraper[];
		selectedScrapers: string[];
		manualSearchMode: boolean;
		manualSearchInput: string;
		rescrapePreset?: string;
		rescrapeScalarStrategy: ScalarStrategy;
		onApplyPreset: (preset: 'conservative' | 'gap-fill' | 'aggressive') => void;
		onExecute: (mode: { manualSearchMode: boolean; manualSearchInput: string; showOfflineEvidence?: boolean }) => void;
	}

	let {
		show = $bindable(false),
		rescraping,
		rescrapeMovieId,
		rescrapeMovieName,
		bulkMovieCount = undefined,
		availableScrapers,
		selectedScrapers = $bindable([]),
		manualSearchMode = $bindable(false),
		manualSearchInput = $bindable(''),
		rescrapePreset = $bindable(undefined),
		rescrapeScalarStrategy = $bindable('prefer-nfo'),
		onApplyPreset,
		onExecute
	}: Props = $props();

	let showOfflineEvidence = $state(false);
	$effect(() => { if (!show) showOfflineEvidence = false; });

	function close() {
		if (rescraping) return;
		show = false;
	}

	const presetCards = [
		{ id: 'conservative' as const, label: m.browse_preset_conservative, desc: m.browse_preset_conservative_desc },
		{ id: 'gap-fill' as const, label: m.browse_preset_gap_fill, desc: m.browse_preset_gap_fill_desc },
		{ id: 'aggressive' as const, label: m.browse_preset_aggressive, desc: m.browse_preset_aggressive_desc }
	];

	const strategyCards: { value: ScalarStrategy; label: () => string; desc: () => string; fullWidth?: boolean }[] = [
		{ value: 'prefer-nfo', label: m.browse_prefer_nfo, desc: m.review_prefer_nfo_desc },
		{ value: 'prefer-scraper', label: m.browse_prefer_scraped, desc: m.browse_prefer_scraped_desc },
		{ value: 'preserve-existing', label: m.browse_preserve_existing, desc: m.browse_preserve_existing_desc },
		{ value: 'fill-missing-only', label: m.browse_fill_missing_only, desc: m.browse_fill_missing_only_desc },
		{ value: '', label: m.review_replace_all, desc: m.review_replace_all_desc, fullWidth: true }
	];
</script>

<Modal
	{show}
	onClose={close}
	maxWidthClass="max-w-lg"
	ariaLabelledBy="rescrape-modal-title"
>
	<Card class="w-full flex flex-col max-h-[90vh]">
		<div class="p-6 border-b flex items-center justify-between">
			<h2 id="rescrape-modal-title" class="text-xl font-bold">
					{#if bulkMovieCount}
						{m.review_rescrape_movies_title({ count: bulkMovieCount })}
					{:else}
						{manualSearchMode ? m.review_manual_search_title() : m.review_rescrape_movie_title({ name: rescrapeMovieName || rescrapeMovieId })}
					{/if}
				</h2>
					<Button variant="ghost" size="icon" onclick={close} disabled={rescraping}>
						{#snippet children()}
							<X class="h-4 w-4" />
						{/snippet}
					</Button>
				</div>

				<div class="flex-1 overflow-auto p-6">
					{#if !bulkMovieCount}
					<div class="flex gap-2 mb-6 p-1 bg-accent rounded-lg">
						<button
							onclick={() => (manualSearchMode = false)}
							class="flex-1 px-4 py-2 rounded transition-all {!manualSearchMode ? 'bg-card shadow-sm font-medium' : 'text-muted-foreground hover:text-foreground'}"
						>
							{m.review_rescrape_from_file()}
						</button>
						<button
							onclick={() => (manualSearchMode = true)}
							class="flex-1 px-4 py-2 rounded transition-all {manualSearchMode ? 'bg-card shadow-sm font-medium' : 'text-muted-foreground hover:text-foreground'}"
						>
							{m.review_manual_search_title()}
						</button>
					</div>
					{/if}

					{#if manualSearchMode}
						<div class="space-y-4">
							<div>
								<label for="manual-search-input" class="text-sm font-medium mb-2 block">
									{m.review_search_input_label()}
								</label>
								<input
									id="manual-search-input"
									type="text"
									bind:value={manualSearchInput}
									placeholder={m.review_search_input_placeholder()}
									class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all font-mono text-sm"
								/>
								<p class="text-xs text-muted-foreground mt-2">
									{m.review_search_input_hint()}
								</p>
							</div>

							<div>
								<p class="text-sm text-muted-foreground mb-4">
									{m.review_select_scrapers_aggregate()}
								</p>

								<ScraperSelector
									scrapers={availableScrapers}
									bind:selected={selectedScrapers}
									disabled={false}
								/>
							</div>
						</div>
					{:else}
						<p class="text-sm text-muted-foreground mb-4">
							Select which scrapers to use for fetching fresh metadata. The results will be
							aggregated according to your configured priorities.
						</p>

						<ScraperSelector
							scrapers={availableScrapers}
							bind:selected={selectedScrapers}
							disabled={false}
						/>
					{/if}

					<div class="mt-6 space-y-4">
						<div>
							<h3 class="font-semibold mb-2">{m.browse_nfo_merge_strategy()}</h3>
							<p class="text-sm text-muted-foreground mb-3">
								{m.review_nfo_merge_strategy_desc()}
							</p>
						</div>

						<div class="space-y-2">
							<div class="flex items-center justify-between">
								<h4 class="text-sm font-medium">{m.browse_quick_presets()}</h4>
								{#if rescrapePreset}
									<button onclick={() => (rescrapePreset = undefined)} class="text-xs text-primary hover:underline">
										{m.browse_clear_preset()}
									</button>
								{/if}
							</div>
							<div class="grid grid-cols-3 gap-2">
								{#each presetCards as preset (preset.id)}
									<button
										onclick={() => onApplyPreset(preset.id)}
										class="p-3 rounded-lg border-2 text-sm transition-all {rescrapePreset === preset.id ? 'border-primary bg-primary/5 font-medium' : 'border-border hover:border-primary/50'}"
									>
										<div class="font-medium">{preset.label()}</div>
										<div class="text-xs text-muted-foreground mt-1">{preset.desc()}</div>
									</button>
								{/each}
							</div>
						</div>

						<div class="space-y-2">
							<h4 class="text-sm font-medium">{m.review_or_choose_individual()}</h4>
							<div class="grid grid-cols-2 gap-2">
								{#each strategyCards as strategy (strategy.value)}
									<button
										onclick={() => {
											rescrapeScalarStrategy = strategy.value;
											rescrapePreset = undefined;
										}}
										class="p-3 rounded-lg border-2 text-sm transition-all {strategy.fullWidth ? 'col-span-2' : ''} {rescrapeScalarStrategy === strategy.value ? 'border-primary bg-primary/5 font-medium' : 'border-border hover:border-primary/50'}"
									>
										<div class="font-medium">{strategy.label()}</div>
										<div class="text-xs text-muted-foreground mt-1">{strategy.desc()}</div>
									</button>
								{/each}
							</div>
						</div>
					</div>
				</div>

				<div class="px-6 pb-4"><OfflineEvidenceOption bind:checked={showOfflineEvidence} disabled={rescraping} /></div>

				<div class="p-6 border-t flex items-center justify-end gap-3">
					<Button variant="outline" onclick={close} disabled={rescraping}>
						{#snippet children()}{m.common_cancel()}{/snippet}
					</Button>
					<Button
						onclick={() => onExecute({ manualSearchMode, manualSearchInput, showOfflineEvidence })}
						disabled={rescraping}
					>
						{#snippet children()}
							{#if rescraping}
								<LoaderCircle class="h-4 w-4 mr-2 animate-spin" />
								{bulkMovieCount ? m.review_rescraping_count_movies({ count: bulkMovieCount }) : (manualSearchMode ? m.review_scraping() : m.review_rescraping())}
							{:else}
								<RotateCcw class="h-4 w-4 mr-2" />
								{bulkMovieCount ? m.review_rescrape_count_movies({ count: bulkMovieCount }) : (manualSearchMode ? m.review_search_button() : m.review_rescrape_button())}
							{/if}
						{/snippet}
					</Button>
				</div>
			</Card>
</Modal>
