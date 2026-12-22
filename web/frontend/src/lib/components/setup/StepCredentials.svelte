<script lang="ts">
	import { ShieldCheck, KeyRound, User, Eye, EyeOff } from 'lucide-svelte';
	import * as m from '$lib/paraglide/messages';

	interface Credentials {
		username: string;
		password: string;
		confirm: string;
	}

	let {
		credentials = $bindable(),
		error = null as string | null,
		submitting = false,
		onSubmit,
	}: {
		credentials: Credentials;
		error?: string | null;
		submitting?: boolean;
		onSubmit?: () => void;
	} = $props();

	let showPassword = $state(false);
	let showConfirm = $state(false);

	let passwordStrength = $derived.by(() => {
		const p = credentials.password;
		if (p.length === 0) return { score: 0, label: '', pct: 0 };
		let score = 0;
		if (p.length >= 8) score++;
		if (p.length >= 12) score++;
		if (/[A-Z]/.test(p) && /[a-z]/.test(p)) score++;
		if (/\d/.test(p) && /[^A-Za-z0-9]/.test(p)) score++;
		const labels = [
			'',
			m.setup_credentials_strength_weak(),
			m.setup_credentials_strength_fair(),
			m.setup_credentials_strength_good(),
			m.setup_credentials_strength_strong(),
		];
		return { score, label: labels[score], pct: (score / 4) * 100 };
	});

	let match = $derived(
		credentials.confirm.length === 0 || credentials.password === credentials.confirm,
	);

	const inputCls =
		'w-full rounded-lg border border-border bg-background py-[0.6rem] pr-3 pl-10 text-[0.92rem] outline-none transition-[border-color,box-shadow] duration-150 focus:border-primary focus:shadow-[0_0_0_3px_hsl(var(--primary)/0.18)] disabled:opacity-60';
	const eyeBtnCls =
		'absolute right-2 inline-flex cursor-pointer rounded-md border-none bg-transparent p-[0.3rem] text-muted-foreground hover:text-foreground';
	const strengthBarColor = (s: number) =>
		s === 2 ? 'bg-[hsl(38_92%_50%)]' : s === 3 ? 'bg-[hsl(142_71%_45%)]' : s === 4 ? 'bg-[hsl(152_76%_40%)]' : 'bg-destructive';
	const strengthTextColor = (s: number) =>
		s === 1 ? 'text-destructive' : s === 2 ? 'text-[hsl(38_92%_45%)]' : s >= 3 ? 'text-[hsl(142_71%_40%)]' : 'text-muted-foreground';
</script>

<div class="mb-6">
	<div class="mb-[0.85rem] inline-flex h-11 w-11 items-center justify-center rounded-xl bg-primary/12 text-primary">
		<ShieldCheck class="h-5 w-5" />
	</div>
	<h1 class="text-[1.6rem] leading-[1.15] font-bold tracking-[-0.02em]">{m.setup_credentials_title()}</h1>
	<p class="mt-[0.4rem] text-[0.92rem] leading-normal text-muted-foreground">{m.setup_credentials_sub()}</p>
</div>

<form
	id="credentials-form"
	class="flex flex-col gap-[1.1rem]"
	onsubmit={(e) => {
		e.preventDefault();
		onSubmit?.();
	}}
>
	{#if error}
		<div class="rounded-lg border border-destructive/40 bg-destructive/10 px-3 py-[0.55rem] text-[0.85rem] text-destructive" role="alert">
			{error}
		</div>
	{/if}

	<label class="flex flex-col gap-[0.4rem]">
		<span class="text-[0.82rem] font-semibold">{m.setup_credentials_username()}</span>
		<div class="relative flex items-center">
			<User class="pointer-events-none absolute left-[0.7rem] h-4 w-4 text-muted-foreground" />
			<input
				class={inputCls}
				type="text"
				required
				autocomplete="username"
				placeholder={m.setup_credentials_placeholder_username()}
				bind:value={credentials.username}
				disabled={submitting}
			/>
		</div>
	</label>

	<label class="flex flex-col gap-[0.4rem]">
		<span class="text-[0.82rem] font-semibold">{m.setup_credentials_password()}</span>
		<div class="relative flex items-center">
			<KeyRound class="pointer-events-none absolute left-[0.7rem] h-4 w-4 text-muted-foreground" />
			<input
				class="{inputCls} pr-10"
				type={showPassword ? 'text' : 'password'}
				required
				minlength="8"
				autocomplete="new-password"
				placeholder={m.setup_credentials_placeholder_password()}
				bind:value={credentials.password}
				disabled={submitting}
			/>
			<button
				type="button"
				class={eyeBtnCls}
				onclick={() => (showPassword = !showPassword)}
				tabindex="0"
				disabled={submitting}
				aria-label={showPassword ? m.setup_credentials_hide_password() : m.setup_credentials_show_password()}
			>
				{#if showPassword}<EyeOff class="h-4 w-4" />{:else}<Eye class="h-4 w-4" />{/if}
			</button>
		</div>
		{#if credentials.password.length > 0}
			<div class="flex items-center gap-[0.6rem]">
				<div class="h-[5px] flex-1 overflow-hidden rounded-full bg-muted">
					<span
						class="block h-full rounded-full transition-[width,background] duration-[240ms] ease-[cubic-bezier(0.33,1,0.68,1)] {strengthBarColor(passwordStrength.score)}"
						data-score={passwordStrength.score}
						style="width: {passwordStrength.pct}%"
					></span>
				</div>
				<span
					class="min-w-12 text-right text-[0.72rem] font-semibold {strengthTextColor(passwordStrength.score)}"
					data-score={passwordStrength.score}
				>
					{passwordStrength.label}
				</span>
			</div>
		{/if}
	</label>

	<label class="flex flex-col gap-[0.4rem]">
		<span class="text-[0.82rem] font-semibold">{m.setup_credentials_confirm()}</span>
		<div class="relative flex items-center">
			<KeyRound class="pointer-events-none absolute left-[0.7rem] h-4 w-4 text-muted-foreground" />
			<input
				class="{inputCls} pr-10"
				type={showConfirm ? 'text' : 'password'}
				required
				minlength="8"
				autocomplete="new-password"
				placeholder={m.setup_credentials_placeholder_confirm()}
				bind:value={credentials.confirm}
				disabled={submitting}
			/>
			<button
				type="button"
				class={eyeBtnCls}
				onclick={() => (showConfirm = !showConfirm)}
				tabindex="0"
				disabled={submitting}
				aria-label={showConfirm ? m.setup_credentials_hide_password() : m.setup_credentials_show_password()}
			>
				{#if showConfirm}<EyeOff class="h-4 w-4" />{:else}<Eye class="h-4 w-4" />{/if}
			</button>
		</div>
		{#if credentials.confirm.length > 0 && !match}
			<span class="text-[0.78rem] text-destructive">{m.setup_err_passwords_mismatch()}</span>
		{/if}
	</label>
</form>

<button type="submit" form="credentials-form" class="sr-only" aria-hidden="true" tabindex="-1"></button>
