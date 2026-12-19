import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, waitFor } from '@testing-library/svelte';
import type { ProfileResponse } from '$lib/api/types';
import * as m from '$lib/paraglide/messages';
import ReviewHeader from './ReviewHeader.svelte';

// Minimal valid prop set; only the fields under test vary.
function renderHeader(overrides: Record<string, unknown> = {}) {
	return render(ReviewHeader, {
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
}

describe('ReviewHeader apply gating', () => {
	it('enables Organize for a valid in-place plan', () => {
		const { getByRole } = renderHeader();
		expect((getByRole('button', { name: /Organize 2 Files/ }) as HTMLButtonElement).disabled).toBe(
			false,
		);
	});

	it('blocks Organize when the effective plan is invalid (both NFO and media skipped)', () => {
		// Regression: the sticky action bar and update-mode button honored
		// applyInvalid, but this header button did not — it submitted a plan
		// the backend rejects.
		const { getByRole } = renderHeader({ operationMode: 'metadata-artwork', applyInvalid: true });
		expect((getByRole('button', { name: /Organize 2 Files/ }) as HTMLButtonElement).disabled).toBe(
			true,
		);
	});

	it('clears the preset when a custom merge strategy is chosen', async () => {
		// Regression: with a preset active, editing a strategy by hand sent
		// contradictory preset + strategy to the backend (rejected). The pure
		// helper (withCustomReviewMergeStrategy) clears it — wire-level pin.
		const { container, getByRole } = renderHeader({
			isUpdateMode: true, // merge strategy controls are update-mode only
			applyPreset: 'aggressive',
		});
		await fireEvent.click(getByRole('button', { name: 'Options' }));

		let scalarSelect: HTMLSelectElement | undefined;
		let presetSelect: HTMLSelectElement | undefined;
		await waitFor(() => {
			const selects = Array.from(container.querySelectorAll('select'));
			scalarSelect = selects.find((s) =>
				Array.from(s.options).some((o) => o.value === 'prefer-nfo'),
			);
			presetSelect = selects.find((s) => Array.from(s.options).some((o) => o.value === 'gap-fill'));
			expect(scalarSelect).toBeTruthy();
			expect(presetSelect).toBeTruthy();
		});
		expect(presetSelect!.value).toBe('aggressive');

		await fireEvent.change(scalarSelect!, { target: { value: 'prefer-nfo' } });

		await waitFor(() => {
			expect(presetSelect!.value).toBe('');
		});
		expect(scalarSelect!.value).toBe('prefer-nfo');
	});

	it('clears replace-existing when downloads are skipped', async () => {
		// Regression: Skip-downloads left Replace-existing checked-but-disabled,
		// submitting skip_download + overwrite_existing_media (backend 400).
		const { container, getByRole } = renderHeader({
			isUpdateMode: true,
			overwriteExistingMedia: true,
		});
		await fireEvent.click(getByRole('button', { name: 'Options' }));

		let overwrite: HTMLInputElement | undefined;
		let skip: HTMLInputElement | undefined;
		await waitFor(() => {
			const boxes = Array.from(
				container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
			);
			overwrite = boxes.find((i) => i.closest('label')?.textContent?.includes('Replace Existing'));
			skip = boxes.find((i) => i.closest('label')?.textContent?.includes('Skip Download'));
			expect(overwrite).toBeTruthy();
			expect(skip).toBeTruthy();
		});
		expect(overwrite!.checked).toBe(true);
		expect(skip!.checked).toBe(false);

		await fireEvent.click(skip!);
		expect(skip!.checked).toBe(true);

		await waitFor(() => {
			expect(overwrite!.checked).toBe(false);
		});
		expect(overwrite!.disabled).toBe(true);
	});

	it('blocks the update-mode button when the plan is invalid', () => {
		const { getByRole } = renderHeader({ isUpdateMode: true, applyInvalid: true });
		expect((getByRole('button', { name: /Update 2 Files/ }) as HTMLButtonElement).disabled).toBe(
			true,
		);
	});
});

it('stacks the heading and wraps actions on narrow screens without dropping controls', async () => {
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
	for (const name of ['Detail', 'Poster', 'Cover']) {
		expect(view.getByRole('button', { name })).toBeTruthy();
	}
	await fireEvent.click(view.getByRole('button', { name: 'Cancel' }));
	await fireEvent.click(view.getByRole('button', { name: 'Organize 2 Files' }));
	expect(onClose).toHaveBeenCalledOnce();
	expect(onOrganizeAll).toHaveBeenCalledOnce();
});

describe('ReviewHeader profile switcher', () => {
	const sampleProfiles: ProfileResponse[] = [
		{
			id: 'prof-anime',
			slug: 'anime',
			name: 'Anime 4K',
			description: '',
			source_dir: '',
			destination_dir: '/media/anime',
			selected_scrapers: [],
			overrides: {},
			overridden_sections: [],
			version: 1,
			created_at: '2026-01-01T00:00:00Z',
			updated_at: '2026-01-01T00:00:00Z',
		},
		{
			id: 'prof-drama',
			slug: 'drama',
			name: 'Drama',
			description: '',
			source_dir: '',
			destination_dir: '/media/drama',
			selected_scrapers: [],
			overrides: {},
			overridden_sections: [],
			version: 1,
			created_at: '2026-01-01T00:00:00Z',
			updated_at: '2026-01-01T00:00:00Z',
		},
	];

	it('renders profile options and invokes onSwapProfile on change', async () => {
		const onSwapProfile = vi.fn();
		const { getByLabelText } = renderHeader({
			profiles: sampleProfiles,
			currentProfileId: 'prof-anime',
			onSwapProfile,
		});

		const select = getByLabelText(m.review_profile_label()) as HTMLSelectElement;
		expect(select.value).toBe('prof-anime');
		expect(Array.from(select.options).map((o) => o.textContent?.trim())).toEqual([
			m.profile_default_option(),
			'Anime 4K',
			'Drama',
		]);

		await fireEvent.change(select, { target: { value: 'prof-drama' } });
		expect(onSwapProfile).toHaveBeenCalledWith('prof-drama');

		await fireEvent.change(select, { target: { value: '' } });
		expect(onSwapProfile).toHaveBeenCalledWith('');
	});

	it('shows disabled missing option and warning badge when profileMissing is true', () => {
		const { getByLabelText, getByText } = renderHeader({
			profiles: sampleProfiles,
			currentProfileId: 'prof-deleted',
			profileMissing: true,
			onSwapProfile: vi.fn(),
		});

		const select = getByLabelText(m.review_profile_label()) as HTMLSelectElement;
		expect(select.value).toBe('prof-deleted');
		const missingOpt = Array.from(select.options).find((o) => o.value === 'prof-deleted');
		expect(missingOpt?.disabled).toBe(true);
		expect(missingOpt?.textContent?.trim()).toBe(m.review_profile_missing_option());
		expect(getByText(m.review_profile_missing_badge())).toBeTruthy();
	});

	it('disables profile select when profileDisabled or swappingProfile is true', () => {
		const disabledView = renderHeader({
			profiles: sampleProfiles,
			profileDisabled: true,
			onSwapProfile: vi.fn(),
		});
		expect(
			(disabledView.getByLabelText(m.review_profile_label()) as HTMLSelectElement).disabled,
		).toBe(true);

		const swappingView = renderHeader({
			profiles: sampleProfiles,
			swappingProfile: true,
			onSwapProfile: vi.fn(),
		});
		expect(
			(swappingView.getByLabelText(m.review_profile_label()) as HTMLSelectElement).disabled,
		).toBe(true);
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
		expect(onUseSuggestedDestination).toHaveBeenCalledOnce();

		await fireEvent.click(getByRole('button', { name: m.review_profile_dismiss_destination() }));
		expect(onDismissSuggestedDestination).toHaveBeenCalledOnce();
	});

	it('hides the duplicate Options toggle in organize detail view, but keeps it in grid and update views', () => {
		const organizeDetail = renderHeader({
			isUpdateMode: false,
			canOrganize: true,
			viewMode: 'detail',
		});
		expect(organizeDetail.queryByRole('button', { name: m.review_options() })).toBeNull();
		organizeDetail.unmount();

		const organizeGridPoster = renderHeader({
			isUpdateMode: false,
			canOrganize: true,
			viewMode: 'grid-poster',
		});
		expect(organizeGridPoster.getByRole('button', { name: m.review_options() })).toBeTruthy();
		organizeGridPoster.unmount();

		const organizeGridCover = renderHeader({
			isUpdateMode: false,
			canOrganize: true,
			viewMode: 'grid-cover',
		});
		expect(organizeGridCover.getByRole('button', { name: m.review_options() })).toBeTruthy();
		organizeGridCover.unmount();

		const updateDetail = renderHeader({
			isUpdateMode: true,
			canOrganize: false,
			viewMode: 'detail',
		});
		expect(updateDetail.getByRole('button', { name: m.review_options() })).toBeTruthy();
		updateDetail.unmount();
	});
});
