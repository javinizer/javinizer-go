import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, waitFor } from '@testing-library/svelte';
import { makeProfile } from '$lib/test-fixtures';
import * as m from '$lib/paraglide/messages';
import ReviewHeader from './ReviewHeader.svelte';

const renderHeader = (overrides: Record<string, unknown> = {}) =>
	render(ReviewHeader, {
		isUpdateMode: false,
		canOrganize: true,
		organizing: false,
		movieResultsLength: 2,
		destinationPath: '',
		operationMode: 'in-place',
		onClose: vi.fn(),
		onUpdateAll: vi.fn(),
		onOrganizeAll: vi.fn(),
		onSaveAll: vi.fn(),
		hasEdits: false,
		editCount: 0,
		savingEdits: false,
		...overrides,
	});

describe('ReviewHeader apply gating', () => {
	it.each([
		['valid in-place plan', {}, /Organize 2 Files/, false],
		[
			'invalid organize plan',
			{ operationMode: 'metadata-artwork', applyInvalid: true },
			/Organize 2 Files/,
			true,
		],
		['invalid update plan', { isUpdateMode: true, applyInvalid: true }, /Update 2 Files/, true],
	])('%s', (_name, overrides, buttonName, disabled) => {
		const { getByRole } = renderHeader(overrides);
		expect((getByRole('button', { name: buttonName }) as HTMLButtonElement).disabled).toBe(
			disabled,
		);
	});

	it('clears preset on custom strategy and clears replace-existing when skipping downloads', async () => {
		const v1 = renderHeader({ isUpdateMode: true, applyPreset: 'aggressive' });
		await fireEvent.click(v1.getByRole('button', { name: 'Options' }));
		let scalar!: HTMLSelectElement;
		let preset!: HTMLSelectElement;
		await waitFor(() => {
			const selects = Array.from(v1.container.querySelectorAll('select'));
			scalar = selects.find((s) => Array.from(s.options).some((o) => o.value === 'prefer-nfo'))!;
			preset = selects.find((s) => Array.from(s.options).some((o) => o.value === 'gap-fill'))!;
			expect(scalar && preset).toBeTruthy();
		});
		expect(preset.value).toBe('aggressive');
		await fireEvent.change(scalar, { target: { value: 'prefer-nfo' } });
		await waitFor(() => expect(preset.value).toBe(''));
		expect(scalar.value).toBe('prefer-nfo');
		v1.unmount();

		const v2 = renderHeader({ isUpdateMode: true, overwriteExistingMedia: true });
		await fireEvent.click(v2.getByRole('button', { name: 'Options' }));
		let overwrite!: HTMLInputElement;
		let skip!: HTMLInputElement;
		await waitFor(() => {
			const boxes = Array.from(
				v2.container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
			);
			overwrite = boxes.find((i) => i.closest('label')?.textContent?.includes('Replace Existing'))!;
			skip = boxes.find((i) => i.closest('label')?.textContent?.includes('Skip Download'))!;
			expect(overwrite && skip).toBeTruthy();
		});
		expect([overwrite.checked, skip.checked]).toEqual([true, false]);
		await fireEvent.click(skip);
		expect(skip.checked).toBe(true);
		await waitFor(() => expect(overwrite.checked).toBe(false));
		expect(overwrite.disabled).toBe(true);
	});
});

it('stacks heading and wraps actions on narrow screens without dropping controls', async () => {
	const onClose = vi.fn();
	const onOrganizeAll = vi.fn();
	const view = renderHeader({ onClose, onOrganizeAll });
	const headingRow = view.getByRole('heading', { name: 'Review & Edit Metadata' }).parentElement!
		.parentElement!;
	expect(headingRow.classList.contains('flex-col')).toBe(true);
	expect(headingRow.classList.contains('xl:flex-row')).toBe(true);
	const actions = view.getByRole('button', { name: 'Cancel' }).parentElement!;
	expect(actions.classList.contains('flex-wrap')).toBe(true);
	expect(actions.classList.contains('min-w-0')).toBe(true);
	for (const name of ['Detail', 'Poster', 'Cover'])
		expect(view.getByRole('button', { name })).toBeTruthy();
	await fireEvent.click(view.getByRole('button', { name: 'Cancel' }));
	await fireEvent.click(view.getByRole('button', { name: 'Organize 2 Files' }));
	expect(onClose).toHaveBeenCalledOnce();
	expect(onOrganizeAll).toHaveBeenCalledOnce();
});

describe('ReviewHeader profile switcher', () => {
	const sampleProfiles = [
		makeProfile({
			id: 'prof-anime',
			slug: 'anime',
			name: 'Anime 4K',
			destination_dir: '/media/anime',
		}),
		makeProfile({
			id: 'prof-drama',
			slug: 'drama',
			name: 'Drama',
			destination_dir: '/media/drama',
		}),
	];

	it('renders profile options, swaps selection, handles missing and disabled states', async () => {
		const onSwapProfile = vi.fn();
		const v1 = renderHeader({
			profiles: sampleProfiles,
			currentProfileId: 'prof-anime',
			onSwapProfile,
		});
		const select = v1.getByLabelText(m.common_profile()) as HTMLSelectElement;
		expect(select.value).toBe('prof-anime');
		expect(Array.from(select.options).map((o) => o.textContent?.trim())).toEqual([
			m.profile_default_option(),
			'Anime 4K',
			'Drama',
		]);
		await fireEvent.change(select, { target: { value: 'prof-drama' } });
		await fireEvent.change(select, { target: { value: '' } });
		expect(onSwapProfile.mock.calls).toEqual([['prof-drama'], ['']]);
		v1.unmount();

		const missing = renderHeader({
			profiles: sampleProfiles,
			currentProfileId: 'prof-deleted',
			profileMissing: true,
			onSwapProfile: vi.fn(),
		});
		const missSel = missing.getByLabelText(m.common_profile()) as HTMLSelectElement;
		const missOpt = Array.from(missSel.options).find((o) => o.value === 'prof-deleted');
		expect(missSel.value).toBe('prof-deleted');
		expect(missOpt?.disabled).toBe(true);
		expect(missOpt?.textContent?.trim()).toBe(m.review_profile_missing_option());
		expect(missing.getByText(m.common_profile_missing())).toBeTruthy();
		missing.unmount();

		for (const flag of [{ profileDisabled: true }, { swappingProfile: true }]) {
			const v = renderHeader({ profiles: sampleProfiles, ...flag, onSwapProfile: vi.fn() });
			expect((v.getByLabelText(m.common_profile()) as HTMLSelectElement).disabled).toBe(true);
			v.unmount();
		}
	});

	it('renders suggested destination banner and handles accept and dismiss actions', async () => {
		const onUseSuggestedDestination = vi.fn();
		const onDismissSuggestedDestination = vi.fn();
		const { getByRole, getByText } = renderHeader({
			profiles: sampleProfiles,
			suggestedDestination: '/media/anime',
			onSwapProfile: vi.fn(),
			onUseSuggestedDestination,
			onDismissSuggestedDestination,
		});
		expect(
			getByText(m.review_profile_suggested_dest({ destination: '/media/anime' })),
		).toBeTruthy();
		await fireEvent.click(getByRole('button', { name: m.review_profile_use_destination() }));
		await fireEvent.click(getByRole('button', { name: m.review_profile_dismiss_destination() }));
		expect(onUseSuggestedDestination).toHaveBeenCalledOnce();
		expect(onDismissSuggestedDestination).toHaveBeenCalledOnce();
	});

	it.each([
		[{ isUpdateMode: false, canOrganize: true, viewMode: 'detail' }, false],
		[{ isUpdateMode: false, canOrganize: true, viewMode: 'grid-poster' }, true],
		[{ isUpdateMode: false, canOrganize: true, viewMode: 'grid-cover' }, true],
		[{ isUpdateMode: true, canOrganize: false, viewMode: 'detail' }, true],
	])('Options toggle visibility for %j -> %s', (props, visible) => {
		const view = renderHeader(props);
		expect(Boolean(view.queryByRole('button', { name: m.common_options() }))).toBe(visible);
	});
});
