import { describe, it, expect, vi } from 'vitest';
import { render, fireEvent } from '@testing-library/svelte';
import { readable } from 'svelte/store';
import Navigation from './Navigation.svelte';
import { GITHUB_REPO_URL } from '$lib/constants/links';

vi.mock('$app/stores', () => ({
	page: readable({ url: new URL('http://localhost/browse') }),
}));

vi.mock('$lib/components/UpdateIndicator.svelte', () => ({ default: () => {} }));

vi.mock('$lib/stores/theme.svelte', () => ({
	getThemeStore: () => ({
		current: 'system',
		cycleTheme: vi.fn(),
	}),
}));

if (!Element.prototype.animate) {
	Element.prototype.animate = function () {
		const anim = {
			onfinish: null as (() => void) | null,
			oncancel: null as (() => void) | null,
			cancel() {},
			finish() {
				anim.onfinish?.();
			},
			addEventListener() {},
			removeEventListener() {},
		};
		queueMicrotask(() => anim.onfinish?.());
		return anim as unknown as Animation;
	};
}

describe('Navigation', () => {
	it('renders an external link to the Javinizer GitHub repository', () => {
		const { getByRole } = render(Navigation, {
			props: { authenticated: true, username: 'admin' },
		});

		const link = getByRole('link', { name: 'GitHub' });
		expect(link.getAttribute('href')).toBe(GITHUB_REPO_URL);
		expect(link.getAttribute('target')).toBe('_blank');
		expect(link.getAttribute('rel')).toBe('noopener noreferrer');
		expect(link.getAttribute('title')).toBe('GitHub');
	});

	it('renders navigation links and toggles settings menu', async () => {
		const onLogout = vi.fn();
		const { getByRole, queryByRole } = render(Navigation, {
			props: { authenticated: true, username: 'admin', onLogout },
		});

		expect(getByRole('link', { name: 'Scrape' }).getAttribute('href')).toBe('/browse');
		expect(queryByRole('link', { name: 'Settings' })).toBeNull();

		await fireEvent.click(getByRole('button', { name: 'Settings' }));
		expect(getByRole('link', { name: 'Settings' }).getAttribute('href')).toBe('/settings');
		expect(getByRole('link', { name: 'Logs' }).getAttribute('href')).toBe('/logs');

		await fireEvent.click(getByRole('button', { name: /Logout/ }));
		expect(onLogout).toHaveBeenCalledTimes(1);
	});
});
