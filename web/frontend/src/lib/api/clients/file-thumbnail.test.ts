import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('$app/environment', () => ({ browser: true }));

import { BaseClient } from './common';
import { FileClient } from './jobs';

describe('FileClient.getThumbnailURL', () => {
	const client = new FileClient('http://api.test');
	const originalLocation = window.location;

	afterEach(() => {
		Object.defineProperty(window, 'location', {
			value: originalLocation,
			writable: true,
			configurable: true,
		});
		BaseClient.setSessionID(null);
	});

	it('encodes the path and size for <img> use in the browser', () => {
		BaseClient.setSessionID('abc');
		expect(client.getThumbnailURL('/media/My Videos/ABC-123 #1.mp4', 256)).toBe(
			'http://api.test/api/v1/browse/thumbnail?path=%2Fmedia%2FMy%20Videos%2FABC-123%20%231.mp4&size=256',
		);
	});

	it('versions the URL by mod time so a rewritten file is refetched', () => {
		const before = client.getThumbnailURL('/media/poster.jpg', 256, '2026-01-01T00:00:00Z');
		const after = client.getThumbnailURL('/media/poster.jpg', 256, '2026-01-02T00:00:00Z');
		expect(before).toContain('&v=2026-01-01T00%3A00%3A00Z');
		expect(after).not.toBe(before);
	});

	it('appends the session for the desktop app, where <img> cannot send auth headers', () => {
		Object.defineProperty(window, 'location', {
			value: {
				protocol: 'wails:',
				hostname: 'wails.localhost',
				origin: 'wails://wails.localhost',
				href: 'wails://wails.localhost/',
			},
			writable: true,
			configurable: true,
		});
		BaseClient.setSessionID('abc');
		const url = client.getThumbnailURL('C:\\Videos\\a.mp4', 128);
		expect(url).toContain('/api/v1/browse/thumbnail?path=C%3A%5CVideos%5Ca.mp4&size=128');
		expect(url).toContain('session=abc');
	});
});
