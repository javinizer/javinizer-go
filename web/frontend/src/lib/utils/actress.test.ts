import { describe, it, expect } from 'vitest';
import { formatActressName } from './actress';
import type { ActressName } from './actress';

const a = (over: Partial<ActressName>): ActressName => ({
	first_name: '',
	last_name: '',
	japanese_name: '',
	...over,
});
const both = { first_name: 'Sara', last_name: 'Aoyama' };
const full = { ...both, japanese_name: '青山 sarah' };

describe('formatActressName', () => {
	it.each([
		[both, true, undefined, 'Sara Aoyama'],
		[both, false, undefined, 'Aoyama Sara'],
		[{ first_name: 'Sara' }, true, undefined, 'Sara'],
		[{ first_name: 'Sara' }, false, undefined, 'Sara'],
		[{ last_name: 'Aoyama' }, true, undefined, 'Aoyama'],
		[{ last_name: 'Aoyama' }, false, undefined, 'Aoyama'],
		[{ japanese_name: '青山 sarah' }, false, undefined, '青山 sarah'],
		[{}, false, undefined, 'Unknown'],
		[{}, true, undefined, 'Unknown'],
		[full, true, true, '青山 sarah'],
		[full, false, true, '青山 sarah'],
		[both, true, true, 'Sara Aoyama'],
		[both, false, true, 'Aoyama Sara'],
		[full, true, false, 'Sara Aoyama'],
		[full, false, false, 'Aoyama Sara'],
		[{ japanese_name: '青山 sarah' }, false, true, '青山 sarah'],
	] as const)('%j first=%s ja=%s -> %s', (input, firstNameOrder, japaneseNames, want) => {
		expect(
			formatActressName(a(input), {
				firstNameOrder,
				...(japaneseNames !== undefined ? { japaneseNames } : {}),
			}),
		).toBe(want);
	});

	it('accepts Actress-like objects with extra fields', () => {
		expect(
			formatActressName(
				{ id: 1, ...both, japanese_name: '', thumb_url: 'http://example.com/x.jpg' },
				{ firstNameOrder: true },
			),
		).toBe('Sara Aoyama');
	});
});
