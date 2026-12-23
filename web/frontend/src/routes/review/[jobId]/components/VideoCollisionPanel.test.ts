import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import * as m from '$lib/paraglide/messages';
import VideoCollisionPanel from './VideoCollisionPanel.svelte';
import type { VideoCollision } from '$lib/api/types';

const item: VideoCollision = {
	source: '/incoming/IPX-277.mp4',
	destination: '/library/IPX-277.mp4',
	source_size: 1048576,
	destination_size: 2097152,
	kind: 'file',
	review_token: 'server-receipt',
};

describe('video collision review', () => {
	it('shows paths, sizes and explicit choices with the server receipt', async () => {
		const onDecide = vi.fn();
		const view = render(VideoCollisionPanel, {
			report: { items: [item], new: 0, replaced: 0, skipped: 0, unresolved: 1, same_file: 0 },
			pending: false,
			error: null,
			blocked: true,
			decisions: {},
			onReview: vi.fn(),
			onDecide,
		});
		expect(view.getByText(/incoming\/IPX-277/)).toBeTruthy();
		expect(view.getByText(/2 MiB/)).toBeTruthy();
		await fireEvent.change(view.getByRole('combobox'), { target: { value: 'replace' } });
		expect(onDecide).toHaveBeenCalledWith(item, 'replace');
	});
	it('explains duplicate paths without treating an unknown target as an empty file', async () => {
		const duplicate = { ...item, kind: 'duplicate', destination_size: 0, review_token: undefined };
		const props = {
			report: { items: [duplicate], new: 0, replaced: 0, skipped: 0, unresolved: 1, same_file: 0 },
			pending: false,
			error: null,
			blocked: true,
			decisions: {},
			onReview: vi.fn(),
			onDecide: vi.fn(),
		};
		const view = render(VideoCollisionPanel, props);
		expect(
			view.getByText(/same output path.*contents may differ.*movie IDs or naming templates/),
		).toBeTruthy();
		expect(view.getByText(/library\/IPX-277/)).toBeTruthy();
		expect(view.getByText('(1 MiB)')).toBeTruthy();
		expect(view.queryByText('(0 B)')).toBeNull();
		expect(view.getByText(/resolve or exclude all conflicts before Apply/)).toBeTruthy();
		await view.rerender({
			...props,
			report: { ...props.report, items: [{ ...duplicate, destination_size: 1024 }] },
		});
		expect(view.getByText('(1 KiB)')).toBeTruthy();
		await view.rerender({
			...props,
			report: { ...props.report, items: [{ ...item, destination_size: 0 }] },
		});
		expect(view.getByText('(0 B)')).toBeTruthy();
	});

	it('keeps a skipped new destination actionable after refresh and reload', async () => {
		const skipped = { ...item, kind: 'new', review_token: undefined };
		const competitor = { ...skipped, source: '/incoming/other.mp4' };
		const onDecide = vi.fn();
		const props = {
			report: {
				items: [skipped, competitor],
				new: 1,
				replaced: 0,
				skipped: 1,
				unresolved: 0,
				same_file: 0,
			},
			pending: false,
			error: null,
			blocked: false,
			decisions: {
				[skipped.source]: {
					source: skipped.source,
					destination: skipped.destination,
					policy: 'skip' as const,
					review_token: '',
				},
			},
			onReview: vi.fn(),
			onDecide,
		};
		const first = render(VideoCollisionPanel, props);
		expect((first.getByRole('combobox') as HTMLSelectElement).value).toBe('skip');
		expect(first.getByText(/Skip 1/)).toBeTruthy();
		await first.rerender({ ...props, report: structuredClone(props.report) });
		expect(first.getAllByRole('combobox')).toHaveLength(1);
		first.unmount();
		const reloaded = render(VideoCollisionPanel, {
			...props,
			decisions: JSON.parse(JSON.stringify(props.decisions)),
		});
		await fireEvent.change(reloaded.getByRole('combobox'), { target: { value: 'fail' } });
		expect(onDecide).toHaveBeenLastCalledWith(skipped, 'fail');
		await reloaded.rerender({
			...props,
			decisions: {},
			blocked: true,
			report: {
				...props.report,
				items: [skipped, { ...competitor, kind: 'duplicate' }],
				skipped: 0,
				unresolved: 1,
			},
		});
		await fireEvent.change(reloaded.getByRole('combobox'), { target: { value: 'skip' } });
		expect(onDecide).toHaveBeenLastCalledWith({ ...competitor, kind: 'duplicate' }, 'skip');
	});

	it.each(['symlink', 'directory', 'multipart', 'duplicate', 'unknown'])(
		'never offers replacement for %s',
		(kind) => {
			const view = render(VideoCollisionPanel, {
				report: {
					items: [{ ...item, kind, review_token: undefined }],
					new: 0,
					replaced: 0,
					skipped: 0,
					unresolved: 1,
					same_file: 0,
				},
				pending: false,
				error: null,
				blocked: true,
				decisions: {},
				onReview: vi.fn(),
				onDecide: vi.fn(),
			});
			expect(view.queryByRole('option', { name: 'Replace reviewed video' })).toBeNull();
		},
	);

	it.each([
		{ name: 'initial load', report: null, error: null, show: false },
		{
			name: 'refresh with zero conflicts',
			report: { items: [], new: 1, replaced: 0, skipped: 0, unresolved: 0, same_file: 0 },
			error: null,
			show: false,
		},
		{ name: 'error', report: null, error: 'too many requests', show: true },
		{
			name: 'unresolved conflicts',
			report: { items: [], new: 0, replaced: 0, skipped: 0, unresolved: 1, same_file: 0 },
			error: null,
			show: true,
		},
	])('blocked warning visibility on $name', ({ report, error, show }) => {
		const view = render(VideoCollisionPanel, {
			report,
			pending: false,
			error,
			blocked: true,
			decisions: {},
			onReview: vi.fn(),
			onDecide: vi.fn(),
		});
		const warning = view.queryByText(m.review_video_blocked());
		if (show) expect(warning).not.toBeNull();
		else expect(warning).toBeNull();
		if (error) expect(view.getByRole('alert').textContent).toContain(error);
	});
});
