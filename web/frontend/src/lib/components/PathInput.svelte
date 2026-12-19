<script lang="ts">
	import { apiClient } from '$lib/api/client';
	import { getErrorMessage } from '$lib/utils';
	import type { PathAutocompleteSuggestion } from '$lib/api/types';
	import { Folder, ChevronRight, LoaderCircle, CornerDownLeft, ArrowUp, ArrowDown } from 'lucide-svelte';
	import Button from './ui/Button.svelte';
	import { portalToBody } from '$lib/actions/portal';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		value?: string;
		onchange?: (value: string) => void;
		placeholder?: string;
		whitelistPaths?: string[];
		showNavigateButton?: boolean;
		onnavigate?: (path: string) => void;
		navigateDisabled?: boolean;
		loading?: boolean;
		escapeValue?: string;
		drillOnSelect?: boolean;
		scope?: 'operation' | 'configure';
		id?: string;
		ariaDescribedby?: string;
		ariaInvalid?: boolean;
		required?: boolean;
		class?: string;
	}

	let {
		value = $bindable(''),
		onchange,
		placeholder,
		whitelistPaths = [],
		showNavigateButton = false,
		onnavigate,
		navigateDisabled = false,
		loading = false,
		escapeValue,
		drillOnSelect = false,
		scope = 'operation',
		id,
		ariaDescribedby,
		ariaInvalid = false,
		required = false,
		class: className = ''
	}: Props = $props();

	const effectivePlaceholder = $derived(placeholder ?? m.path_input_placeholder());

	const SEP = '/';

	let focused = $state(false);
	let pathSuggestions = $state<PathAutocompleteSuggestion[]>([]);
	let suggestionTotal = $state(0);
	let suggestionPath = '';
	let suggestionList = $state<HTMLDivElement>();
	let activeIndex = $state(-1);
	let userNavigated = $state(false);
	let pendingDown = false;
	let autocompleteLoading = $state(false);
	let autocompleteDebounceId: ReturnType<typeof setTimeout> | null = null;
	let autocompleteRequestToken = 0;
	let blurTimeoutId: ReturnType<typeof setTimeout> | null = null;
	let inputEl = $state<HTMLInputElement | null>(null);
	let autocompleteError = $state<string | null>(null);

	let whitelistSuggestions = $derived.by(() => {
		if (whitelistPaths.length === 0) return [];
		return whitelistPaths.map((p) => ({
			name: p.split(/[\\/]/).pop() || p,
			path: p,
			is_dir: true
		} as PathAutocompleteSuggestion));
	});

	let displayedSuggestions = $derived.by(() => {
		if (pathSuggestions.length > 0) return pathSuggestions;
		if (!focused) return [];
		const input = value.trim().toLowerCase();
		if (input === '' && whitelistSuggestions.length > 0) return whitelistSuggestions;
		if (input !== '' && whitelistSuggestions.length > 0) {
			const filtered = whitelistSuggestions.filter((s) =>
				s.path.toLowerCase().includes(input) || s.name.toLowerCase().includes(input)
			);
			if (filtered.length > 0) return filtered;
		}
		return [];
	});

	let showSuggestions = $derived(focused && displayedSuggestions.length > 0);

	function currentFragment(): string {
		const trimmed = value.trim();
		const idx = Math.max(trimmed.lastIndexOf(SEP), trimmed.lastIndexOf('\\'));
		if (idx === -1) return trimmed;
		return trimmed.slice(idx + 1);
	}

	function cancelRequest() {
		pendingDown = false;
		autocompleteRequestToken += 1;
		if (autocompleteDebounceId) {
			clearTimeout(autocompleteDebounceId);
			autocompleteDebounceId = null;
		}
		autocompleteLoading = false;
	}

	function clearSuggestions() {
		cancelRequest();
		if (suggestionList) suggestionList.scrollTop = 0;
		suggestionTotal = 0;
		pathSuggestions = [];
		activeIndex = -1;
		userNavigated = false;
		autocompleteError = null;
	}

	function clampActive() {
		const n = displayedSuggestions.length;
		if (n === 0) {
			activeIndex = -1;
			return;
		}
		if (activeIndex < 0) activeIndex = 0;
		if (activeIndex >= n) activeIndex = n - 1;
	}

	function loadMore() {
		if (autocompleteLoading || blurTimeoutId || pathSuggestions.length >= suggestionTotal) return;
		void fetchSuggestions(suggestionPath, pathSuggestions.length);
	}

	async function fetchSuggestions(inputPath: string, offset = 0) {
		const requestToken = ++autocompleteRequestToken;
		autocompleteLoading = true;
		try {
			const response = await apiClient.autocompletePath({
				path: inputPath,
				offset,
				scope
			});
			if (requestToken !== autocompleteRequestToken || !focused) return;
			suggestionPath = inputPath;
			suggestionTotal = response.total;
			if (offset) {
				pathSuggestions.push(...response.suggestions);
				if (pendingDown && response.suggestions.length) activeIndex = offset;
			} else {
				pathSuggestions = response.suggestions;
				activeIndex = -1;
				if (suggestionList) suggestionList.scrollTop = 0;
			}
			autocompleteError = null;
		} catch (e) {
			if (requestToken !== autocompleteRequestToken || offset) return;
			pathSuggestions = [];
			activeIndex = -1;
			const msg = getErrorMessage(e, '');
			if (scope === 'operation' && (msg.includes('403') || msg.includes('allowed directories'))) {
				if (msg.includes('no allowed directories configured')) {
					autocompleteError = m.path_input_no_allowed_dirs();
				} else if (msg.includes('outside allowed directories') || msg.includes('path outside')) {
					autocompleteError = m.common_path_outside_allowed();
				} else {
					autocompleteError = null;
				}
			} else {
				autocompleteError = null;
			}
		} finally {
			if (requestToken === autocompleteRequestToken) {
				pendingDown = false;
				autocompleteLoading = false;
			}
		}
	}

	function withTrailingSep(p: string): string {
		if (p === '' || p.endsWith(SEP) || p.endsWith('\\')) return p;
		const sep = p.includes('\\') && !p.includes(SEP) ? '\\' : SEP;
		return p + sep;
	}

	function selectSuggestion(suggestion: PathAutocompleteSuggestion) {
		const drill = drillOnSelect;
		const next = drill ? withTrailingSep(suggestion.path) : suggestion.path;
		value = next;
		onchange?.(next);
		onnavigate?.(next);
		clearSuggestions();
		if (blurTimeoutId) {
			clearTimeout(blurTimeoutId);
			blurTimeoutId = null;
		}
		if (inputEl) {
			inputEl.focus();
			const end = value.length;
			requestAnimationFrame(() => {
				inputEl?.setSelectionRange(end, end);
			});
		}
		if (drill) {
			void fetchSuggestions(next);
		}
	}

	function handleKeydown(e: KeyboardEvent) {
		const n = displayedSuggestions.length;
		if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && n > 0) {
			e.preventDefault();
			userNavigated = true;
			pendingDown = e.key === 'ArrowDown' && activeIndex === n - 1 && n < suggestionTotal;
			if (e.key === 'ArrowUp') {
				activeIndex = activeIndex <= 0 ? n - 1 : activeIndex - 1;
			} else if (!pendingDown) {
				activeIndex = (activeIndex + 1) % n;
			}
			if (activeIndex >= n - 3) loadMore();
		} else if (e.key === 'Tab' && n > 0 && userNavigated && activeIndex >= 0) {
			e.preventDefault();
			selectSuggestion(displayedSuggestions[activeIndex]);
		} else if (e.key === 'Enter') {
			if (userNavigated && showSuggestions && activeIndex >= 0 && displayedSuggestions[activeIndex]) {
				e.preventDefault();
				selectSuggestion(displayedSuggestions[activeIndex]);
				return;
			}
			focused = false;
			clearSuggestions();
			onnavigate?.(value.trim());
		} else if (e.key === 'Escape') {
			if (escapeValue !== undefined) value = escapeValue;
			focused = false;
			clearSuggestions();
		}
	}

	function handleInput() {
		focused = document.activeElement === inputEl;
		clearSuggestions();
		onchange?.(value);
		const inputPath = value.trim();
		if (!focused || !inputPath) return;

		autocompleteDebounceId = setTimeout(() => {
			void fetchSuggestions(inputPath);
		}, 120);
	}

	function handleFocus() {
		focused = true;
		if (blurTimeoutId) {
			clearTimeout(blurTimeoutId);
			blurTimeoutId = null;
		}
	}

	function handleBlur() {
		cancelRequest();
		blurTimeoutId = setTimeout(() => {
			focused = false;
			clearSuggestions();
			blurTimeoutId = null;
		}, 120);
	}

	$effect(() => {
		void displayedSuggestions;
		clampActive();
	});

	$effect(() => {
		if (!userNavigated) return;
		const list = suggestionList;
		const row = list?.children[activeIndex] as HTMLElement | undefined;
		if (list && row) {
			const bottom = row.offsetTop + row.offsetHeight;
			if (row.offsetTop < list.scrollTop) list.scrollTop = row.offsetTop;
			else if (bottom > list.scrollTop + list.clientHeight) list.scrollTop = bottom - list.clientHeight;
		}
	});

	let popoverStyle = $state('');

	function repositionPopover() {
		if (!inputEl) return;
		const r = inputEl.getBoundingClientRect();
		const below = window.innerHeight - r.bottom - 4;
		const above = r.top - 4;
		const openAbove = below < 352 && above > below;
		const anchor = openAbove ? `bottom:${window.innerHeight - above}px` : `top:${r.bottom + 4}px`;
		const height = Math.max(0, (openAbove ? above : below) - 8);
		popoverStyle = `position:fixed;${anchor};max-height:${height}px;left:${Math.round(r.left)}px;width:${Math.round(r.width)}px;z-index:50;`;
	}

	$effect(() => {
		if (!showSuggestions) return;
		repositionPopover();
		const onScrollResize = () => repositionPopover();
		window.addEventListener('scroll', onScrollResize, true);
		window.addEventListener('resize', onScrollResize);
		const id = requestAnimationFrame(repositionPopover);
		return () => {
			window.removeEventListener('scroll', onScrollResize, true);
			window.removeEventListener('resize', onScrollResize);
			cancelAnimationFrame(id);
		};
	});
</script>

<div class="relative flex-1">
	<input
		bind:this={inputEl}
		{id}
		type="text"
		aria-label={showNavigateButton ? m.filebrowser_edit_path() : undefined}
		aria-describedby={ariaDescribedby}
		aria-invalid={ariaInvalid}
		aria-required={required}
		{required}
		bind:value
		onkeydown={handleKeydown}
		oninput={handleInput}
		onfocus={handleFocus}
		onblur={handleBlur}
		placeholder={effectivePlaceholder}
		autocomplete="off"
		spellcheck="false"
		class="ac-input w-full px-3 py-1.5 pr-9 border rounded-md bg-background focus:outline-none focus:ring-2 focus:ring-primary focus:border-primary transition-all font-mono text-sm {className}"
	/>

	{#if autocompleteLoading}
		<div class="ac-spinner absolute inset-y-0 right-3 flex items-center text-muted-foreground">
			<LoaderCircle class="h-3.5 w-3.5 animate-spin" />
		</div>
	{/if}

	{#if showSuggestions}
		<div use:portalToBody style={popoverStyle} class="ac-popover flex flex-col rounded-lg border border-border bg-popover text-popover-foreground shadow-xl shadow-black/10 overflow-hidden">
			<div class="ac-head flex items-center justify-between px-3 py-1.5 border-b border-border/60 bg-muted/40">
				<span class="text-[0.65rem] font-semibold uppercase tracking-wider text-muted-foreground">{m.path_input_folders()}</span>
				<span class="text-[0.65rem] tabular-nums text-muted-foreground/70">{suggestionTotal || displayedSuggestions.length}</span>
			</div>
			<div
				bind:this={suggestionList}
				class="relative min-h-0 max-h-72 overflow-y-auto py-0.5"
				onscroll={({ currentTarget: list }) => {
					if (list.scrollHeight - list.scrollTop - list.clientHeight < 64) loadMore();
				}}
			>
				{#each displayedSuggestions as suggestion, index (suggestion.path)}
					{@const frag = currentFragment().toLowerCase()}
					{@const matched = frag !== '' && suggestion.name.toLowerCase().startsWith(frag)}
					{@const rest = matched ? suggestion.name.slice(frag.length) : ''}
					<button
						type="button"
						onmousedown={(event) => {
							event.preventDefault();
							selectSuggestion(suggestion);
						}}
						class="ac-row group w-full flex items-center gap-2.5 px-2.5 py-1.5 text-left transition-colors
							{index === activeIndex ? 'bg-accent text-accent-foreground' : 'hover:bg-accent/50'}"
					>
						<Folder class="h-4 w-4 shrink-0 {index === activeIndex ? 'text-primary' : 'text-blue-500/80'}" />
						<div class="min-w-0 flex-1 flex items-baseline gap-1">
							{#if matched}
								<span class="ac-match font-semibold truncate">{suggestion.name.slice(0, frag.length)}</span><span class="truncate font-medium opacity-90">{rest}</span>
							{:else}
								<span class="truncate font-medium">{suggestion.name}</span>
							{/if}
						</div>
						<span class="ac-path hidden sm:block truncate text-[0.7rem] text-muted-foreground font-mono max-w-[40%]">{suggestion.path}</span>
						<ChevronRight class="h-3.5 w-3.5 shrink-0 opacity-0 group-hover:opacity-100 transition-opacity text-muted-foreground" />
					</button>
				{/each}
			</div>
			<div class="ac-foot hidden sm:flex items-center gap-3 px-3 py-1.5 border-t border-border/60 bg-muted/30 text-[0.65rem] text-muted-foreground/80">
				<span class="flex items-center gap-1"><ArrowUp class="h-3 w-3" /><ArrowDown class="h-3 w-3" /> {m.path_input_hint_navigate()}</span>
				<span class="flex items-center gap-1"><CornerDownLeft class="h-3 w-3" /> {m.path_input_hint_select()}</span>
				<span class="ml-auto">{m.path_input_hint_dismiss()}</span>
			</div>
		</div>
	{/if}
	{#if autocompleteError}
		<p class="mt-1 text-xs text-muted-foreground">{autocompleteError}</p>
	{/if}
</div>

{#if showNavigateButton}
	<Button variant="outline" size="sm" class="h-8" onclick={() => onnavigate?.(value.trim())} disabled={!value.trim() || navigateDisabled || loading} title={m.path_input_navigate_title()} aria-label={m.path_input_navigate_title()}>
		{#snippet children()}
			<CornerDownLeft class="h-4 w-4" />
		{/snippet}
	</Button>
{/if}

<style>
	.ac-popover {
		animation: ac-pop 120ms cubic-bezier(0.16, 1, 0.3, 1) both;
		transform-origin: top center;
	}
	@keyframes ac-pop {
		from { transform: translateY(-4px) scaleY(0.98); }
		to { transform: translateY(0) scaleY(1); }
	}
	.ac-row {
		animation: ac-row-in 100ms cubic-bezier(0.16, 1, 0.3, 1) both;
	}
	@keyframes ac-row-in {
		from { opacity: 0; transform: translateX(-2px); }
		to { opacity: 1; transform: translateX(0); }
	}
</style>
