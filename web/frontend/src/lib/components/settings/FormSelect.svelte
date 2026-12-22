<script lang="ts">
	interface Option {
		value: string;
		label: string;
	}

	interface Props {
		id: string;
		label: string;
		description?: string;
		descriptionId?: string;
		value: string;
		options: readonly Option[];
		selectClass: string;
		wrapperClass?: string;
		onchange: (value: string) => void;
	}

	let {
		id,
		label,
		description,
		descriptionId,
		value,
		options,
		selectClass,
		wrapperClass = 'py-4 border-b border-border',
		onchange,
	}: Props = $props();
</script>

<div class={wrapperClass}>
	<label class="block text-sm font-medium mb-2" for={id}>{label}</label>
	<select
		{id}
		class={selectClass}
		aria-describedby={descriptionId}
		{value}
		onchange={(e) => onchange(e.currentTarget.value)}
	>
		{#each options as opt (opt.value)}
			<option value={opt.value}>{opt.label}</option>
		{/each}
	</select>
	{#if description}
		<p id={descriptionId} class="text-xs text-muted-foreground mt-1">{description}</p>
	{/if}
</div>
