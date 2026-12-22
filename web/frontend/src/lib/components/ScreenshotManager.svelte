<script lang="ts">
	import { retryDmmPreview } from '$lib/utils/dmm-preview';
	import * as m from '$lib/paraglide/messages';
	import { flip } from 'svelte/animate';
	import { quintOut } from 'svelte/easing';
	import { isFallbackSourcePreview, resolveFallbackPreviewUrl } from '$lib/utils/poster-fallback';
	import type { Movie } from '$lib/api/types';
	import { apiClient } from '$lib/api/client';
	import { confirmDialog } from '$lib/stores/dialog.svelte';
	import Button from './ui/Button.svelte';
	import Card from './ui/Card.svelte';
	import ImageViewer from './ImageViewer.svelte';
	import { tooltip } from '$lib/actions/tooltip';
	import VideoModal from './VideoModal.svelte';
	import { Plus, Trash2, Image as ImageIcon, ImagePlus, Play, Info, ChevronDown } from 'lucide-svelte';

	interface Props {
		movie: Movie;
		displayPosterUrl?: string;
		posterFallbackMode?: string;
		onUpdate: (movie: Movie) => void;
		onUseScreenshotAsPoster?: (url: string) => void;
		onUseScreenshotAsCover?: (url: string) => void;
		fieldSources?: Record<string, string>;
		showFieldSources?: boolean;
	}

	let {
		movie,
		displayPosterUrl,
		posterFallbackMode,
		onUpdate,
		onUseScreenshotAsPoster,
		onUseScreenshotAsCover,
		fieldSources,
		showFieldSources = false,
	}: Props = $props();

	let screenshots = $state<string[]>([]);
	let posterUrl = $state('');
	let coverUrl = $state('');
	let trailerUrl = $state('');
	let newScreenshotUrl = $state('');
	let posterPreviewError = $state(false);
	let coverPreviewError = $state(false);
	let screenshotErrors = $state<Set<string>>(new Set());
	let showViewer = $state(false);
	let viewerIndex = $state(0);
	let showCoverViewer = $state(false);
	let showTrailerModal = $state(false);
	let showDisclaimer = $state(false);
	let clearCropState = $state(false);

	$effect(() => {
		screenshots = movie.screenshot_urls || [];
		posterUrl = movie.poster_url || '';
		coverUrl = movie.cover_url || '';
		trailerUrl = movie.trailer_url || '';
	});

	let fallbackSourcePreview = $derived(isFallbackSourcePreview(movie, posterFallbackMode));
	let posterPreviewUrl = $derived(resolveFallbackPreviewUrl(movie, posterFallbackMode, displayPosterUrl));
	let screenshotsSignature = $derived(screenshots.join('\u0000'));

	$effect(() => { posterUrl; posterPreviewUrl; posterPreviewError = false; });
	$effect(() => { coverUrl; coverPreviewError = false; });
	$effect(() => { screenshotsSignature; screenshotErrors = new Set(); });

	const urlInputCls =
		'w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all font-mono text-sm';

	function notifyParent(clearCrop = false) {
		onUpdate({
			...movie,
			screenshot_urls: screenshots,
			poster_url: posterUrl,
			cover_url: coverUrl,
			trailer_url: trailerUrl,
			...(clearCrop || clearCropState
				? { should_crop_poster: false, cropped_poster_url: '', poster_crop_bounds: null, poster_crop_source_full: false }
				: {}),
		});
		clearCropState = false;
	}

	function addScreenshot() {
		if (!newScreenshotUrl.trim()) return;
		screenshots = [...screenshots, newScreenshotUrl.trim()];
		newScreenshotUrl = '';
		notifyParent();
	}

	function removeScreenshot(index: number) {
		screenshots = screenshots.filter((_, i) => i !== index);
		notifyParent();
	}

	async function removeAllScreenshots() {
		if (screenshots.length === 0) return;
		if (!(await confirmDialog(
			m.screenshot_remove_confirm_title(),
			m.screenshot_remove_confirm_body({ count: screenshots.length }),
			{ variant: 'danger', confirmLabel: m.screenshot_remove_confirm_action() },
		))) return;
		screenshots = [];
		showViewer = false;
		viewerIndex = 0;
		notifyParent();
	}

	async function useScreenshotAsPoster(url: string) {
		if (onUseScreenshotAsPoster) return onUseScreenshotAsPoster(url);
		if (!(await confirmDialog(m.screenshot_use_poster_title(), m.screenshot_use_poster_body(), { confirmLabel: m.screenshot_use_poster_action() }))) return;
		clearCropState = true;
		posterUrl = url;
		notifyParent();
	}

	async function useScreenshotAsCover(url: string) {
		if (onUseScreenshotAsCover) return onUseScreenshotAsCover(url);
		if (!(await confirmDialog(m.screenshot_use_cover_title(), m.screenshot_use_cover_body(), { confirmLabel: m.screenshot_use_cover_action() }))) return;
		coverUrl = url;
		notifyParent();
	}

	const previewImageURL = (url: string) =>
		!url ? '' : url.startsWith('/') ? url : apiClient.getPreviewImageURL(url);

	function sourceText(fieldKey: string): string | null {
		if (!showFieldSources || !fieldSources) return null;
		const source = fieldSources[fieldKey]?.trim();
		if (!source) return null;
		const normalized = source.toLowerCase();
		if (normalized === 'nfo') return m.screenshot_via_nfo();
		if (normalized === 'merged') return m.screenshot_via_merged();
		if (normalized === 'empty') return m.screenshot_empty_source();
		return m.screenshot_via_source({ source });
	}
</script>

{#snippet mediaHeader(title: string, fieldKey: string)}
	{@const src = sourceText(fieldKey)}
	<h3 class="text-lg font-semibold mb-3 flex items-center gap-2">
		<span>{title}</span>
		{#if src}<span class="text-xs font-normal text-muted-foreground">{src}</span>{/if}
	</h3>
{/snippet}

{#snippet urlField(id: string, label: string, fieldKey: string, value: string, onValue: (v: string) => void, onCommit: () => void)}
	{@const src = sourceText(fieldKey)}
	<div>
		<label for={id} class="text-sm font-medium mb-1 block">
			{label}
			{#if src}<span class="text-xs font-normal text-muted-foreground ml-2">{src}</span>{/if}
		</label>
		<input
			{id}
			type="url"
			{value}
			oninput={(e) => onValue(e.currentTarget.value)}
			onchange={onCommit}
			placeholder="https://..."
			class={urlInputCls}
		/>
	</div>
{/snippet}

<div class="space-y-6">
	<div>
		{@render mediaHeader(m.screenshot_poster_image(), 'poster_url')}
		<div class="space-y-3">
			{@render urlField('poster-url', m.screenshot_poster_url(), 'poster_url', posterUrl, (v) => (posterUrl = v), () => notifyParent(true))}
			<div>
				<div class="text-sm font-medium mb-1 block">
					{fallbackSourcePreview ? m.review_poster_fallback_source() : m.screenshot_preview()}{!fallbackSourcePreview && movie.should_crop_poster ? ' (' + m.screenshot_preview_cropped().replace('Preview (Cropped)', 'Cropped') + ')' : ''}
				</div>
				{#if posterPreviewUrl}
					<div class="w-full max-w-xs aspect-2/3 overflow-hidden rounded border relative">
						{#if movie.should_crop_poster && !displayPosterUrl && !fallbackSourcePreview}
							<img
								src={previewImageURL(posterUrl)}
								alt={m.screenshot_poster_alt()}
								class="absolute h-full"
								style="right: 0; width: auto; min-width: 211.8%; object-fit: cover; object-position: right center;"
								hidden={posterPreviewError}
								onerror={(e) => { posterPreviewError = !retryDmmPreview(e.currentTarget, previewImageURL(posterUrl)); }}
							/>
						{:else}
							<img
								src={previewImageURL(posterPreviewUrl)}
								alt={m.screenshot_poster_alt()}
								class="w-full h-full object-contain"
								hidden={posterPreviewError}
								onerror={(e) => { posterPreviewError = !retryDmmPreview(e.currentTarget, previewImageURL(posterPreviewUrl || '')); }}
							/>
						{/if}
					</div>
				{:else}
					<div class="w-full max-w-xs aspect-2/3 bg-accent rounded border flex items-center justify-center text-muted-foreground">
						<div class="text-center">
							<ImageIcon class="h-12 w-12 mx-auto mb-2 opacity-50" />
							<p class="text-sm">{m.screenshot_no_poster()}</p>
						</div>
					</div>
				{/if}
			</div>
		</div>
	</div>

	<div>
		{@render mediaHeader(m.screenshot_cover_image(), 'cover_url')}
		<div class="space-y-3">
			{@render urlField('cover-url', m.screenshot_cover_url(), 'cover_url', coverUrl, (v) => (coverUrl = v), () => notifyParent())}
			<div>
				<div class="text-sm font-medium mb-1 block">{m.screenshot_preview()}</div>
				{#if coverUrl}
					<button onclick={() => (showCoverViewer = true)} class="w-full rounded border overflow-hidden hover:opacity-80 transition-opacity cursor-pointer">
						<img
							src={previewImageURL(coverUrl)}
							alt={m.screenshot_cover_alt()}
							class="w-full"
							hidden={coverPreviewError}
							onerror={(e) => { coverPreviewError = !retryDmmPreview(e.currentTarget, previewImageURL(coverUrl)); }}
						/>
					</button>
				{:else}
					<div class="w-full h-48 bg-accent rounded border flex items-center justify-center text-muted-foreground">
						<div class="text-center">
							<ImageIcon class="h-12 w-12 mx-auto mb-2 opacity-50" />
							<p class="text-sm">{m.screenshot_no_cover()}</p>
						</div>
					</div>
				{/if}
			</div>
		</div>
	</div>

	<div>
		{@render mediaHeader(m.screenshot_trailer(), 'trailer_url')}
		<div class="space-y-3">
			{@render urlField('trailer-url', m.screenshot_trailer_url(), 'trailer_url', trailerUrl, (v) => (trailerUrl = v), () => notifyParent())}
			<div>
				<div class="text-sm font-medium mb-1 block">{m.screenshot_preview()}</div>
				{#if trailerUrl}
					<button onclick={() => (showTrailerModal = true)} class="w-full h-48 bg-accent rounded border flex items-center justify-center text-primary hover:bg-accent/80 transition-colors cursor-pointer">
						<div class="text-center">
							<Play class="h-12 w-12 mx-auto mb-2" />
							<p class="text-sm font-medium">{m.screenshot_play_trailer()}</p>
						</div>
					</button>
				{:else}
					<div class="w-full h-48 bg-accent rounded border flex items-center justify-center text-muted-foreground">
						<div class="text-center">
							<Play class="h-12 w-12 mx-auto mb-2 opacity-50" />
							<p class="text-sm">{m.screenshot_no_trailer()}</p>
						</div>
					</div>
				{/if}
			</div>
		</div>
	</div>

	<div>
		<div class="flex items-center justify-between mb-3">
			<h3 class="text-lg font-semibold flex items-center gap-2">
				<span>{m.screenshot_section_title({ count: screenshots.length })}</span>
				{#if sourceText('screenshot_urls')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('screenshot_urls')}</span>
				{/if}
			</h3>
			{#if screenshots.length > 0}
				<Button variant="outline" size="sm" onclick={removeAllScreenshots} class="text-destructive border-destructive/30 hover:bg-destructive/10 hover:text-destructive" title={m.screenshot_remove_all_title()}>
					{#snippet children()}<Trash2 class="h-4 w-4" />{m.screenshot_remove_all()}{/snippet}
				</Button>
			{/if}
		</div>

		<div class="mb-3">
			<button onclick={() => (showDisclaimer = !showDisclaimer)} class="flex items-center gap-1.5 text-xs text-muted-foreground hover:text-foreground transition-colors">
				<Info class="h-3 w-3" />
				<span>{m.screenshot_why_fewer()}</span>
				<ChevronDown class="h-3 w-3 transition-transform {showDisclaimer ? 'rotate-180' : ''}" />
			</button>
			{#if showDisclaimer}
				<p class="mt-1.5 text-xs text-muted-foreground pl-5">{m.screenshot_filter_disclaimer()}</p>
			{/if}
		</div>

		<div class="flex gap-2 mb-4">
			<input
				type="url"
				bind:value={newScreenshotUrl}
				onkeydown={(e) => { if (e.key === 'Enter') addScreenshot(); }}
				placeholder={m.screenshot_add_placeholder()}
				class="flex-1 {urlInputCls}"
			/>
			<Button onclick={addScreenshot} disabled={!newScreenshotUrl.trim()}>
				{#snippet children()}<Plus class="h-4 w-4 mr-2" />{m.common_add()}{/snippet}
			</Button>
		</div>

		{#if screenshots.length === 0}
			<div class="text-center py-8 text-muted-foreground border-2 border-dashed rounded-lg">
				<ImageIcon class="h-12 w-12 mx-auto mb-2 opacity-50" />
				<p>{m.screenshot_empty()}</p>
				<p class="text-xs mt-1">{m.screenshot_empty_hint()}</p>
			</div>
		{:else}
			<div class="grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-4">
				{#each screenshots as url, index (`${url}-${index}`)}
					<div animate:flip={{ duration: 220, easing: quintOut }}>
						<Card class="p-2 group relative">
							<button onclick={() => { viewerIndex = index; showViewer = true; }} class="w-full cursor-pointer hover:opacity-80 transition-opacity">
								<img
									src={previewImageURL(url)}
									alt={m.screenshot_alt_index({ index: index + 1 })}
									class="w-full aspect-video object-cover rounded"
									hidden={screenshotErrors.has(url)}
									onerror={(e) => { if (!retryDmmPreview(e.currentTarget, previewImageURL(url))) screenshotErrors = new Set([...screenshotErrors, url]); }}
								/>
							</button>
							<div class="mt-2 flex items-center gap-1">
								<p class="text-xs text-muted-foreground truncate flex-1" title={url}>
									{m.screenshot_alt_index({ index: index + 1 })}
								</p>
								<span class="inline-flex" use:tooltip={m.screenshot_use_as_poster()}>
									<Button variant="ghost" size="sm" onclick={() => useScreenshotAsPoster(url)} class="p-1 h-auto">
										{#snippet children()}<ImagePlus class="h-3 w-3" />{/snippet}
									</Button>
								</span>
								<span class="inline-flex" use:tooltip={m.screenshot_use_as_cover()}>
									<Button variant="ghost" size="sm" onclick={() => useScreenshotAsCover(url)} class="p-1 h-auto">
										{#snippet children()}<ImageIcon class="h-3 w-3" />{/snippet}
									</Button>
								</span>
								<Button variant="ghost" size="sm" onclick={() => removeScreenshot(index)} class="text-destructive hover:bg-destructive/10 p-1 h-auto">
									{#snippet children()}<Trash2 class="h-3 w-3" />{/snippet}
								</Button>
							</div>
						</Card>
					</div>
				{/each}
			</div>
		{/if}
	</div>
</div>

<ImageViewer bind:show={showViewer} images={screenshots.map((url) => previewImageURL(url))} initialIndex={viewerIndex} onClose={() => (showViewer = false)} />
<ImageViewer bind:show={showCoverViewer} images={[previewImageURL(coverUrl)]} initialIndex={0} title={m.screenshot_cover_viewer_title()} onClose={() => (showCoverViewer = false)} />
<VideoModal bind:show={showTrailerModal} videoUrl={trailerUrl} title={m.screenshot_trailer_viewer_title()} onClose={() => (showTrailerModal = false)} />
