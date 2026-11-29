<script lang="ts">
	import { page } from '$app/stores';
	import { browser } from '$app/environment';
	import { cubicOut } from 'svelte/easing';
	import { fly } from 'svelte/transition';
	import {
		FolderOpen,
		Settings,
		Film,
		Users,
		LogOut,
		Activity,
		FileText,
		ChevronDown,
		Sun,
		Moon,
		Monitor,
		Tags,
		Type,
		Github
	} from 'lucide-svelte';
	import { GITHUB_REPO_URL } from '$lib/constants/links';
	import { getThemeStore } from '$lib/stores/theme.svelte';
	import type { Theme } from '$lib/stores/theme.svelte';
	import UpdateIndicator from '$lib/components/UpdateIndicator.svelte';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		authenticated?: boolean;
		username?: string;
		onLogout?: () => Promise<void> | void;
	}

	let { authenticated = false, username = '', onLogout }: Props = $props();

	const themeStore = getThemeStore();

	const navItems = $derived([
		{ href: '/browse', label: m.nav_scrape(), icon: FolderOpen },
		{ href: '/jobs', label: m.nav_jobs(), icon: Activity },
		{ href: '/actresses', label: m.nav_actresses(), icon: Users },
		{ href: '/genres', label: m.nav_genres(), icon: Tags },
		{ href: '/words', label: m.nav_words(), icon: Type }
	]);

	const subMenuItems = $derived([
		{ href: '/logs', label: m.nav_logs(), icon: FileText },
		{ href: '/settings', label: m.nav_settings(), icon: Settings }
	]);

	let subMenuOpen = $state(false);

	const currentPath = $derived($page.url.pathname);

	const isSubMenuActive = $derived(
		subMenuItems.some((item) => currentPath === item.href || currentPath.startsWith(item.href + '/'))
	);

	const ThemeIcon = $derived(
		themeStore.current === 'dark' ? Moon : themeStore.current === 'light' ? Sun : Monitor
	);

	const themeLabel = $derived(
		themeStore.current === 'dark' ? m.nav_theme_dark() : themeStore.current === 'light' ? m.nav_theme_light() : m.nav_theme_system()
	);

	function toggleSubMenu() {
		subMenuOpen = !subMenuOpen;
	}

	function closeSubMenu() {
		subMenuOpen = false;
	}

	function handleSubMenuClick() {
		closeSubMenu();
	}

	function handleClickOutside(event: MouseEvent) {
		const target = event.target as HTMLElement;
		if (!target.closest('[data-submenu]')) {
			closeSubMenu();
		}
	}
</script>

<svelte:window onclick={handleClickOutside} onkeydown={(e) => { if (e.key === 'Escape' && subMenuOpen) subMenuOpen = false; }} />

<nav
	class="sticky top-0 z-50 border-b bg-card/95 backdrop-blur supports-backdrop-filter:bg-card/80"
	in:fly|local={{ y: -10, duration: 220, easing: cubicOut }}
>
	<div class="container mx-auto px-4">
		<div class="flex items-center justify-between h-16">
			<!-- Logo -->
			<a href="/" class="flex shrink-0 items-center gap-2 font-bold text-xl transition-opacity duration-200 hover:opacity-80">
				<Film class="h-6 w-6 text-primary" />
				<span class="hidden sm:inline">{m.nav_app_name()}</span>
			</a>

			<!-- Nav Links -->
			<div class="min-w-0 flex items-center gap-1">
				<div class="min-w-0 flex items-center gap-1 overflow-x-auto">
				{#each navItems as item}
					{@const Icon = item.icon}
					<a
						href={item.href}
						class="flex shrink-0 items-center gap-2 px-2 py-2 rounded-md transition-all duration-200 sm:px-4 {currentPath ===
						item.href
							? 'bg-primary text-primary-foreground shadow-sm -translate-y-0.5'
							: 'hover:bg-accent hover:-translate-y-px'}"
					>
						<Icon class="h-4 w-4" />
						<span class="hidden md:inline">{item.label}</span>
					</a>
				{/each}

				</div>

				<!-- Update available indicator (hidden when up-to-date / disabled).
				Browser-only: UpdateIndicator uses TanStack Query (useQueryClient),
				which requires a QueryClientProvider. The SSR branch of +layout.svelte
				renders Navigation without a provider, so mounting this during SSR
				would throw. The indicator is an interactive, API-polling widget with
				no SSR value, so gating on `browser` is the correct fix.
				The fixed-size grid cell reserves the slot pre-hydration (no layout
				shift) and MUST stay OUTSIDE the overflow-x-auto scroll container
				above: a non-visible overflow-x makes overflow-y compute to auto, so
				the indicator's absolute popover would be clipped into the nav's
				scroll area and render "inline" instead of overlaying the page. -->
				<div class="grid h-10 w-10 shrink-0 place-items-center">
					{#if browser}<UpdateIndicator />{/if}
				</div>

				<a
					href={GITHUB_REPO_URL}
					target="_blank"
					rel="noopener noreferrer"
					aria-label={m.nav_github()}
					title={m.nav_github()}
					class="flex shrink-0 items-center justify-center px-2 py-2 rounded-md transition-all duration-200 hover:bg-accent hover:-translate-y-px sm:px-3"
				>
					<Github class="h-4 w-4" />
				</a>

				<!-- Settings & Logs dropdown -->
				<div class="relative shrink-0" data-submenu>
					<button
						type="button"
						onclick={toggleSubMenu}
						aria-label={m.nav_settings()}
						aria-expanded={subMenuOpen}
						aria-controls="navigation-settings-menu"
						aria-haspopup="true"
						class="flex shrink-0 items-center gap-1.5 px-2 py-2 rounded-md transition-all duration-200 sm:px-3 {isSubMenuActive
							? 'bg-primary text-primary-foreground shadow-sm -translate-y-0.5'
							: 'hover:bg-accent hover:-translate-y-px'}"
					>
						<Settings class="h-4 w-4" />
						<ChevronDown
							class="h-3 w-3 transition-transform duration-200 {subMenuOpen ? 'rotate-180' : ''}"
						/>
					</button>

					{#if subMenuOpen}
						<div
							id="navigation-settings-menu"
							class="absolute right-0 top-full z-50 mt-1 w-48 rounded-lg border bg-card p-1 shadow-lg"
							in:fly={{ y: -4, duration: 120 }}
						>
							<button
								type="button"
								onclick={() => themeStore.cycleTheme()}
								class="flex items-center gap-2.5 px-3 py-2 rounded-md text-sm transition-all duration-150 hover:bg-accent hover:translate-x-0.5 w-full"
							>
								<ThemeIcon class="h-4 w-4" />
							<span>{themeLabel}</span>
							</button>

							<div class="my-1 border-t"></div>

							{#each subMenuItems as item}
								{@const Icon = item.icon}
								<a
									href={item.href}
									onclick={handleSubMenuClick}
									class="flex items-center gap-2.5 px-3 py-2 rounded-md text-sm transition-all duration-150 {currentPath ===
									item.href
										? 'bg-accent text-accent-foreground font-medium'
										: 'hover:bg-accent hover:translate-x-0.5'}"
								>
									<Icon class="h-4 w-4" />
									{item.label}
								</a>
							{/each}
						</div>
					{/if}
				</div>

				{#if authenticated}
					<button
						type="button"
						class="flex shrink-0 items-center gap-2 px-2 py-2 rounded-md transition-all duration-200 hover:bg-accent hover:-translate-y-px hover:text-destructive sm:px-4"
						onclick={() => onLogout?.()}
						title={m.nav_logout()}
					>
						<LogOut class="h-4 w-4" />
						<span class="hidden md:inline">{username ? `${username} · ${m.nav_logout()}` : m.nav_logout()}</span>
					</button>
				{/if}
			</div>
		</div>
	</div>
</nav>
