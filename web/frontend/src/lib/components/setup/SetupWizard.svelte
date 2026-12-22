<script lang="ts">
	import { onMount } from 'svelte';
	import { cubicOut, quintOut } from 'svelte/easing';
	import { scale } from 'svelte/transition';
	import { apiClient } from '$lib/api/client';
	import { getErrorMessage } from '$lib/utils';
	import { BaseClient } from '$lib/api/clients/common';
	import { toastStore } from '$lib/stores/toast';
	import { getThemeStore } from '$lib/stores/theme.svelte';
	import { websocketStore } from '$lib/stores/websocket';
	import { currentLocaleChoice } from '$lib/i18n/locale';
	import Button from '$lib/components/ui/Button.svelte';
	import StepCredentials from './StepCredentials.svelte';
	import StepCredentialsSuccess from './StepCredentialsSuccess.svelte';
	import StepDirectories from './StepDirectories.svelte';
	import StepScrapers from './StepScrapers.svelte';
	import type { Scraper } from '$lib/api/types';
	import { ArrowLeft, ArrowRight, Check, Loader2 } from 'lucide-svelte';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		onComplete: () => void;
		onSessionCreated?: () => void;
	}

	let { onComplete, onSessionCreated }: Props = $props();

	type StepId = 'credentials' | 'directories' | 'scrapers';

	const steps: { id: StepId; label: string; hint: string }[] = [
		{ id: 'credentials', label: m.setup_step_credentials_label(), hint: m.setup_step_credentials_hint() },
		{ id: 'directories', label: m.setup_step_directories_label(), hint: m.setup_step_directories_hint() },
		{ id: 'scrapers', label: m.setup_step_scrapers_label(), hint: m.setup_step_scrapers_hint() },
	];

	let stepIndex = $state(0);
	let submitting = $state(false);
	let error = $state<string | null>(null);
	let credentials = $state({ username: '', password: '', confirm: '' });
	let credentialsRegistered = $state(false);
	let registeredUsername = $state('');
	let registeredAt = $state(new Date());
	let sessionActive = $state(false);
	let inCredentialsSuccess = $derived(stepIndex === 0 && credentialsRegistered);
	let dirs = $state<string[]>([]);
	let availableScrapers = $state<Scraper[]>([]);
	let selectedScrapers = $state<string[]>([]);
	let scrapersLoading = $state(false);
	let scrapersFetched = $state(false);
	let stageEl = $state<HTMLElement | null>(null);
	let stageHeight = $state<number | null>(null);
	let heightReady = $state(false);

	const TRANSITION_MS = 360;

	$effect(() => {
		const el = stageEl;
		if (!el) return;
		const measure = () => {
			stageHeight = el.offsetHeight;
			heightReady = true;
		};
		measure();
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(measure);
		ro.observe(el);
		return () => ro.disconnect();
	});

	let isLastStep = $derived(stepIndex === steps.length - 1);

	function gotoStep(index: number) {
		if (index < 0 || index >= steps.length) return;
		stepIndex = index;
		error = null;
	}

	async function fetchScrapers() {
		if (scrapersFetched || scrapersLoading) return;
		scrapersLoading = true;
		try {
			availableScrapers = await apiClient.getScrapers();
			selectedScrapers = availableScrapers.filter((s) => s.enabled).map((s) => s.name);
		} catch {
			error = m.setup_err_load_scrapers();
			toastStore.error(m.setup_err_load_scrapers_short(), 4000);
		} finally {
			scrapersLoading = false;
			scrapersFetched = true;
		}
	}

	let dirsPrefilled = $state(false);
	async function prefillDefaultDir() {
		if (dirsPrefilled || dirs.length > 0) return;
		dirsPrefilled = true;
		try {
			const { path } = await apiClient.getCurrentWorkingDirectory();
			if (path && dirs.length === 0 && stepIndex <= 1) dirs = [path];
		} catch {}
	}

	async function handleCredentialsNext() {
		error = null;
		if (credentials.password !== credentials.confirm) {
			error = m.setup_err_passwords_mismatch();
			return;
		}
		submitting = true;
		try {
			const result = await apiClient.setupAuth({
				username: credentials.username,
				password: credentials.password,
			});
			registeredUsername = credentials.username;
			registeredAt = new Date();
			sessionActive = Boolean(result?.session_id);
			credentials.password = '';
			credentials.confirm = '';
			if (result?.session_id) BaseClient.setSessionID(result.session_id);
			websocketStore.connect();
			credentialsRegistered = true;
			onSessionCreated?.();
		} catch (e) {
			error = getErrorMessage(e, m.setup_err_create_admin());
		} finally {
			submitting = false;
		}
	}

	function handleCredentialsContinue() {
		gotoStep(1);
		toastStore.success(m.setup_toast_admin_created(), 3000);
	}

	function handleDirectoriesNext() {
		error = null;
		gotoStep(2);
	}

	function handleDirectoriesSkip() {
		error = null;
		dirs = [];
		gotoStep(2);
	}

	async function handleScrapersFinish() {
		error = null;
		submitting = true;
		try {
			const fresh = await apiClient.getConfig();
			const sec = fresh?.api?.security;
			await apiClient.updateSecurityConfig({
				allowed_directories: dirs,
				denied_directories: [...(sec?.denied_directories ?? [])],
				allow_unc: sec?.allow_unc ?? false,
				allowed_unc_servers: [...(sec?.allowed_unc_servers ?? [])],
			});

			if (fresh.api?.security) fresh.api.security.allowed_directories = dirs;
			const sc = (fresh.scrapers ?? {}) as Record<string, unknown>;
			if (availableScrapers.length > 0) {
				sc.priority = [...selectedScrapers];
				for (const scraper of availableScrapers) {
					if (!sc[scraper.name]) sc[scraper.name] = {};
					(sc[scraper.name] as Record<string, unknown>).enabled = selectedScrapers.includes(scraper.name);
				}
				fresh.scrapers = sc as typeof fresh.scrapers;
			}
			const localeChoice = currentLocaleChoice();
			if (localeChoice !== 'auto') {
				if (!fresh.ui) fresh.ui = { language: 'auto' };
				fresh.ui.language = localeChoice;
			}
			await apiClient.updateConfig(fresh);
			toastStore.success(m.setup_toast_complete(), 4000);
			onComplete();
		} catch (e) {
			error = getErrorMessage(e, m.setup_err_save_config());
		} finally {
			submitting = false;
		}
	}

	function handleBack() {
		if (stepIndex === 2) gotoStep(1);
	}

	function handleNext() {
		if (inCredentialsSuccess) void handleCredentialsContinue();
		else if (stepIndex === 0) void handleCredentialsNext();
		else if (stepIndex === 1) void handleDirectoriesNext();
		else void handleScrapersFinish();
	}

	let canProceed = $derived.by(() => {
		if (inCredentialsSuccess) return true;
		if (submitting) return false;
		if (stepIndex === 0) {
			return (
				credentials.username.trim().length > 0 &&
				credentials.password.length >= 8 &&
				credentials.confirm.length >= 8
			);
		}
		return !(isLastStep && scrapersLoading);
	});

	let nextLabel = $derived(
		inCredentialsSuccess
			? m.setup_next_continue_library()
			: submitting
				? stepIndex === 0
					? m.setup_creating()
					: isLastStep
						? m.setup_finishing()
						: m.setup_saving()
				: isLastStep
					? m.setup_next_finish()
					: stepIndex === 0
						? m.setup_next_create_admin()
						: m.setup_next_continue(),
	);

	onMount(() => {
		getThemeStore().initTheme();
	});

	$effect(() => {
		if (stepIndex === 2) void fetchScrapers();
	});

	$effect(() => {
		if (credentialsRegistered) void prefillDefaultDir();
	});
</script>

<div class="grid min-h-screen w-full grid-cols-[minmax(280px,1fr)_minmax(0,2fr)] max-[900px]:grid-cols-1">
	<aside
		class="relative isolate flex flex-col overflow-hidden bg-[radial-gradient(120%_100%_at_0%_0%,hsl(224_76%_12%)_0%,hsl(222_84%_6%)_55%,hsl(222_84%_4%)_100%)] px-9 py-11 text-[hsl(210_40%_98%)] max-[900px]:px-6 max-[900px]:pt-8 max-[900px]:pb-6"
	>
		<div class="pointer-events-none absolute -top-20 -right-[90px] z-0 h-[320px] w-[320px] rounded-full bg-[hsl(217_91%_60%/0.5)] opacity-55 blur-[72px] max-[900px]:h-[220px] max-[900px]:w-[220px]"></div>
		<div class="pointer-events-none absolute -bottom-[70px] -left-[60px] z-0 h-[260px] w-[260px] rounded-full bg-[hsl(265_85%_62%/0.32)] opacity-55 blur-[72px]"></div>
		<div
			class="pointer-events-none absolute inset-0 z-0 bg-[radial-gradient(hsl(210_40%_98%/0.07)_1px,transparent_1px)] bg-[length:22px_22px] [mask-image:radial-gradient(120%_90%_at_30%_20%,black_0%,transparent_78%)]"
		></div>

		<div class="relative z-[1] flex h-full flex-col">
			<div
				class="inline-flex text-[hsl(217_91%_60%)] drop-shadow-[0_6px_18px_hsl(217_91%_60%/0.45)]"
				in:scale|local={{ start: 0.8, duration: 420, easing: quintOut }}
			>
				<svg viewBox="0 0 512 512" width="34" height="34" aria-hidden="true">
					<rect width="512" height="512" rx="112" fill="currentColor" />
					<path
						d="M330 150v198c0 54-37 88-92 88-44 0-74-19-92-58l52-26c9 19 23 29 41 29 22 0 36-16 36-42V150h55z"
						fill="#ffffff"
					/>
				</svg>
			</div>
			<div
				class="mt-4 bg-gradient-to-b from-[hsl(210_40%_98%)] to-[hsl(210_40%_82%)] bg-clip-text font-sans text-[1.85rem] font-bold tracking-[-0.02em] text-transparent"
			>
				Javinizer
			</div>

			<nav
				class="relative mt-12 flex flex-col gap-[1.4rem] max-[900px]:mt-7 max-[900px]:gap-4"
				aria-label={m.setup_stepper_aria()}
			>
				<div
					class="absolute top-2 bottom-2 left-[17px] w-[2px] overflow-hidden rounded-full bg-[hsl(210_40%_98%/0.12)]"
					aria-hidden="true"
				>
					<div
						class="w-full rounded-full bg-gradient-to-b from-[hsl(217_91%_65%)] to-[hsl(265_85%_62%)] transition-[height] duration-[360ms] ease-[cubic-bezier(0.33,1,0.68,1)]"
						style="height: {Math.max(0, (stepIndex / (steps.length - 1)) * 100)}%"
					></div>
				</div>
				{#each steps as step, i (step.id)}
					{@const active = stepIndex === i}
					{@const done = stepIndex > i}
					<div
						class="relative flex items-start gap-[0.85rem] transition-opacity duration-[220ms] ease-[cubic-bezier(0.33,1,0.68,1)] {active
							? 'opacity-100'
							: done
								? 'opacity-[0.78]'
								: 'opacity-50'}"
						aria-current={active ? 'step' : undefined}
					>
						<div
							class="z-[1] flex h-9 w-9 shrink-0 items-center justify-center rounded-full border-[1.5px] text-[0.85rem] font-semibold transition-all duration-[240ms] ease-[cubic-bezier(0.33,1,0.68,1)] {active
								? 'scale-[1.06] border-transparent bg-[linear-gradient(140deg,hsl(217_91%_62%),hsl(265_85%_60%))] shadow-[0_0_0_4px_hsl(217_91%_60%/0.18),0_8px_20px_hsl(217_91%_55%/0.4)]'
								: done
									? 'border-[hsl(217_91%_60%/0.5)] bg-[hsl(217_84%_18%)] text-[hsl(217_91%_75%)]'
									: 'border-[hsl(210_40%_98%/0.18)] bg-[hsl(217_84%_10%)]'}"
						>
							{#if done}
								<Check class="h-4 w-4" />
							{:else}
								<span class={active ? 'text-[hsl(210_40%_98%)]' : 'text-[hsl(210_40%_88%)]'}>{i + 1}</span>
							{/if}
						</div>
						<div class="pt-[0.35rem]">
							<div class="text-[0.95rem] font-semibold tracking-[-0.01em]">{step.label}</div>
							<div class="mt-[0.1rem] text-[0.78rem] text-[hsl(210_40%_72%)]">{step.hint}</div>
						</div>
					</div>
				{/each}
			</nav>

			<div class="mt-auto pt-8">
				<div class="inline-flex items-center gap-2 text-[0.72rem] tracking-[0.12em] text-[hsl(210_40%_70%)] uppercase">
					<span class="h-1.5 w-1.5 rounded-full bg-[hsl(217_91%_65%)] shadow-[0_0_12px_hsl(217_91%_65%)]"></span>
					{m.setup_step_of({ current: stepIndex + 1, total: steps.length })}
				</div>
			</div>
		</div>
	</aside>

	<main class="flex items-stretch justify-center bg-background px-6 py-8 max-[900px]:px-4 max-[900px]:py-5">
		<div class="flex w-full max-w-[640px] flex-col justify-center gap-6 py-6">
			<div
				class="relative w-full"
				style="height: {stageHeight !== null ? `${stageHeight}px` : 'auto'}; transition: {heightReady
					? `height ${TRANSITION_MS}ms cubic-bezier(0.33, 1, 0.68, 1)`
					: 'none'};"
			>
				{#key `${stepIndex}-${credentialsRegistered}`}
					<div
						class="absolute top-0 right-0 left-0 origin-top rounded-[calc(var(--radius)+6px)] border border-border bg-card p-9 shadow-[0_1px_2px_hsl(222_84%_4%/0.04),0_24px_60px_-28px_hsl(222_84%_4%/0.25)] will-change-[transform,opacity] max-[900px]:p-6"
						bind:this={stageEl}
						in:scale|local={{ start: 1.03, duration: TRANSITION_MS, easing: cubicOut }}
						out:scale|local={{ start: 0.985, duration: TRANSITION_MS, easing: cubicOut }}
					>
						{#if stepIndex === 0 && credentialsRegistered}
							<StepCredentialsSuccess username={registeredUsername} {sessionActive} {registeredAt} />
						{:else if stepIndex === 0}
							<StepCredentials bind:credentials {error} {submitting} onSubmit={handleNext} />
						{:else if stepIndex === 1}
							<StepDirectories bind:dirs {error} {submitting} />
						{:else}
							<StepScrapers
								bind:selected={selectedScrapers}
								scrapers={availableScrapers}
								loading={scrapersLoading}
								{error}
								{submitting}
							/>
						{/if}
					</div>
				{/key}
			</div>

			<div class="relative z-[2] flex items-center justify-between gap-3">
				{#if stepIndex === 2}
					<Button variant="ghost" onclick={handleBack} disabled={submitting}>
						{#snippet children()}
							<ArrowLeft class="h-4 w-4" />
							{m.setup_back()}
						{/snippet}
					</Button>
				{:else}
					<div></div>
				{/if}

				<div class="ml-auto flex items-center gap-2">
					{#if stepIndex === 1}
						<Button variant="ghost" onclick={handleDirectoriesSkip} disabled={submitting}>
							{#snippet children()}{m.setup_skip_for_now()}{/snippet}
						</Button>
					{/if}
					<Button onclick={handleNext} disabled={!canProceed}>
						{#snippet children()}
							{#if submitting}
								<Loader2 class="h-4 w-4 animate-spin" />
							{:else if !inCredentialsSuccess && isLastStep}
								<Check class="h-4 w-4" />
							{:else}
								<ArrowRight class="h-4 w-4" />
							{/if}
							{nextLabel}
						{/snippet}
					</Button>
				</div>
			</div>
		</div>
	</main>
</div>
