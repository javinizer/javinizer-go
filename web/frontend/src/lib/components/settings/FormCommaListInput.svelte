<script lang="ts">
	import FormTextInput from './FormTextInput.svelte';
	import FormTemplateInput from './FormTemplateInput.svelte';
	import { commaListEqual, formatCommaList, parseCommaList } from '$lib/utils/comma-list';

	interface Props {
		resetKey: unknown;
		value: string[] | string | null | undefined;
		defaultValue?: string[];
		label: string;
		description?: string;
		placeholder?: string;
		id?: string;
		disabled?: boolean;
		as?: 'text' | 'template';
		showTagList?: boolean;
		clickableTags?: boolean;
		onchange: (parsed: string[]) => void;
	}

	let {
		resetKey,
		value,
		defaultValue,
		label,
		description,
		placeholder,
		id,
		disabled = false,
		as = 'text',
		showTagList = false,
		clickableTags = true,
		onchange,
	}: Props = $props();

	let lastResetKey: unknown = Symbol();
	let draft = $state('');

	$effect(() => {
		const key = resetKey;
		const keyChanged = key !== lastResetKey;
		const external =
			value == null
				? defaultValue
				: Array.isArray(value)
					? value
					: parseCommaList(value);
		if (keyChanged || !commaListEqual(parseCommaList(draft), external)) {
			draft = formatCommaList(external);
		}
		lastResetKey = key;
	});

	function handleChange(val: string) {
		draft = val;
		onchange(parseCommaList(val));
	}

	function handleBlur(val: string) {
		const parsed = parseCommaList(val);
		onchange(parsed);
		draft = formatCommaList(parsed);
	}
</script>

{#if as === 'template'}
	<FormTemplateInput
		{id}
		{label}
		{description}
		value={draft}
		{placeholder}
		{disabled}
		{showTagList}
		{clickableTags}
		onchange={handleChange}
		onblur={handleBlur}
	/>
{:else}
	<FormTextInput
		{id}
		{label}
		{description}
		value={draft}
		{placeholder}
		{disabled}
		onchange={handleChange}
		onblur={handleBlur}
	/>
{/if}
