<script lang="ts">
	import { fly, scale } from 'svelte/transition';
	import { cubicOut, quintOut } from 'svelte/easing';
	import { ShieldCheck, Fingerprint } from 'lucide-svelte';
	import * as m from '$lib/paraglide/messages';
	import { formatDate } from '$lib/i18n/format';

	interface Props {
		username: string;
		sessionActive: boolean;
		registeredAt: Date;
	}

	let { username, sessionActive, registeredAt }: Props = $props();

	let time = $derived(formatDate(registeredAt, { hour: '2-digit', minute: '2-digit' }));
	let date = $derived(
		formatDate(registeredAt, { year: 'numeric', month: 'short', day: '2-digit' }).toUpperCase(),
	);
</script>

<div class="flex flex-col items-center gap-[1.35rem] pt-2 pb-1 text-center">
	<div
		class="relative flex h-[104px] w-[104px] items-center justify-center"
		in:scale={{ start: 0.6, duration: 520, easing: quintOut }}
	>
		<div
			class="anim-burst absolute -inset-[22px] rounded-full bg-[radial-gradient(circle_at_50%_50%,hsl(152_76%_42%/0.32)_0%,transparent_62%),conic-gradient(from_0deg,hsl(152_76%_45%/0.18),transparent_25%,hsl(217_91%_60%/0.16),transparent_60%,hsl(152_76%_45%/0.18))] blur-[6px]"
		></div>
		<svg class="absolute h-[104px] w-[104px] overflow-visible" viewBox="0 0 120 120" aria-hidden="true">
			<circle class="stroke-border" cx="60" cy="60" r="52" fill="none" stroke-width="3" />
			<circle
				class="anim-ring origin-[60px_60px] -rotate-90 stroke-[hsl(152_71%_45%)] drop-shadow-[0_0_6px_hsl(152_71%_50%/0.45)] [stroke-dasharray:100] [stroke-dashoffset:100]"
				cx="60"
				cy="60"
				r="52"
				fill="none"
				stroke-width="3"
				stroke-linecap="round"
				pathLength="100"
			/>
			<path
				class="anim-check stroke-[hsl(152_71%_42%)] drop-shadow-[0_1px_2px_hsl(152_71%_45%/0.4)] [stroke-dasharray:100] [stroke-dashoffset:100]"
				d="M42 61 L54 73 L80 47"
				fill="none"
				stroke-width="4.5"
				stroke-linecap="round"
				stroke-linejoin="round"
				pathLength="100"
			/>
		</svg>
		<div
			class="anim-core relative flex h-14 w-14 items-center justify-center rounded-full border border-[hsl(152_71%_80%)] bg-[hsl(152_71%_96%)] shadow-[inset_0_0_0_3px_hsl(0_0%_100%/0.6)]"
		>
			<ShieldCheck class="h-[26px] w-[26px] text-[hsl(152_71%_38%)]" />
		</div>
	</div>

	<div class="flex flex-col items-center gap-[0.35rem]" in:fly={{ y: 14, duration: 460, delay: 280, easing: cubicOut }}>
		<span class="font-mono text-[0.68rem] font-bold tracking-[0.22em] text-[hsl(152_71%_40%)] uppercase">
			{m.setup_success_kicker()}
		</span>
		<h1 class="font-sans text-[1.7rem] leading-[1.12] font-bold tracking-[-0.025em]">
			{m.setup_success_title()}
		</h1>
		<p class="max-w-[30rem] text-[0.9rem] leading-[1.55] text-muted-foreground">
			{m.setup_success_sub()}
		</p>
	</div>

	<dl
		class="relative mt-[0.4rem] w-full max-w-[26rem] rounded-[14px] border-[1.5px] border-dashed border-border bg-card px-5 pt-[1.1rem] pb-0 shadow-[0_18px_40px_-24px_hsl(222_84%_4%/0.3)]"
		in:fly={{ y: 18, duration: 480, delay: 420, easing: cubicOut }}
	>
		<div class="flex items-center justify-between gap-3 border-b border-dashed border-border pb-[0.85rem]">
			<span class="inline-flex items-center gap-[0.35rem] font-mono text-[0.66rem] font-bold tracking-[0.1em] text-muted-foreground uppercase">
				<Fingerprint class="h-3.5 w-3.5" />
				{m.setup_success_receipt_title()}
			</span>
			<span class="font-mono text-[0.62rem] text-muted-foreground opacity-80">
				№ {username.slice(0, 4).toUpperCase().padEnd(4, '0')}-{registeredAt.getTime().toString().slice(-4)}
			</span>
		</div>

		<div class="flex flex-col gap-[0.65rem] pt-[0.95rem] pb-[1.1rem]">
			<div class="flex items-center justify-between gap-4">
				<dt class="text-[0.72rem] font-semibold tracking-[0.06em] text-muted-foreground uppercase">
					{m.setup_success_receipt_username()}
				</dt>
				<dd class="font-mono text-[0.88rem] font-bold tracking-[-0.01em] text-foreground">{username}</dd>
			</div>
			<div class="flex items-center justify-between gap-4">
				<dt class="text-[0.72rem] font-semibold tracking-[0.06em] text-muted-foreground uppercase">
					{m.setup_success_receipt_password()}
				</dt>
				<dd class="font-mono text-[0.88rem] font-bold tracking-[-0.01em] text-foreground" aria-label={m.setup_success_password_hidden()}>
					<span class="inline-flex items-center gap-[0.4rem]">
						{#each [...Array(8).keys()] as i (i)}<span
							class="anim-dot h-[7px] w-[7px] rounded-full bg-foreground"
							style="animation-delay: {600 + i * 60}ms"
						></span>{/each}
					</span>
				</dd>
			</div>
			<div class="flex items-center justify-between gap-4">
				<dt class="text-[0.72rem] font-semibold tracking-[0.06em] text-muted-foreground uppercase">
					{m.setup_success_receipt_registered()}
				</dt>
				<dd class="font-mono text-[0.88rem] font-bold tracking-[-0.01em] text-foreground">{date} · {time}</dd>
			</div>
			<div class="flex items-center justify-between gap-4">
				<dt class="text-[0.72rem] font-semibold tracking-[0.06em] text-muted-foreground uppercase">
					{m.setup_success_receipt_session()}
				</dt>
				<dd class="inline-flex items-center gap-[0.4rem] font-mono text-[0.78rem] font-bold text-muted-foreground">
					<span
						class="h-2 w-2 rounded-full {sessionActive
							? 'anim-pulse bg-[hsl(152_71%_45%)] opacity-100 shadow-[0_0_0_3px_hsl(152_71%_45%/0.18)]'
							: 'bg-muted-foreground opacity-50'}"
					></span>
					{sessionActive ? m.setup_success_session_active() : m.setup_success_session_pending()}
				</dd>
			</div>
		</div>

		<div
			class="-mx-5 h-[10px] bg-[radial-gradient(circle_at_5px_-2px,transparent_5px,hsl(var(--card))_5.5px)_repeat-x,hsl(var(--card))] bg-[length:10px_10px] [mask-image:linear-gradient(to_bottom,black_60%,transparent_100%)]"
		></div>
		<div class="pt-[0.6rem] pb-[0.9rem] text-center font-mono text-[0.6rem] tracking-[0.05em] text-muted-foreground opacity-75">
			<span>{m.setup_success_receipt_foot()}</span>
		</div>
	</dl>
</div>

<style>
	.anim-burst { animation: burst 900ms cubic-bezier(0.33, 1, 0.68, 1) both; }
	.anim-ring { animation: draw 760ms cubic-bezier(0.65, 0, 0.35, 1) 120ms forwards; }
	.anim-check { animation: draw 360ms cubic-bezier(0.33, 1, 0.68, 1) 720ms forwards; }
	.anim-core { animation: core-in 420ms cubic-bezier(0.33, 1, 0.68, 1) 560ms both; }
	.anim-dot { animation: dot-in 220ms cubic-bezier(0.33, 1, 0.68, 1) both; }
	.anim-pulse { animation: pulse-ring 1.8s ease-in-out infinite; }
	@keyframes burst { from { opacity: 0; transform: scale(0.5); } to { opacity: 1; transform: scale(1); } }
	@keyframes draw { to { stroke-dashoffset: 0; } }
	@keyframes core-in { from { opacity: 0; transform: scale(0.4); } to { opacity: 1; transform: scale(1); } }
	@keyframes dot-in { from { opacity: 0; transform: translateY(3px); } to { opacity: 1; transform: translateY(0); } }
	@keyframes pulse-ring {
		0%, 100% { box-shadow: 0 0 0 3px hsl(152 71% 45% / 0.18); }
		50% { box-shadow: 0 0 0 5px hsl(152 71% 45% / 0.08); }
	}
</style>
