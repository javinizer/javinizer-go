export function parseCommaList(value: string): string[] {
	return value
		.split(',')
		.map((s) => s.trim())
		.filter((s) => s.length > 0);
}

export function formatCommaList(items: string[] | undefined | null): string {
	return items?.join(', ') ?? '';
}

export function commaListEqual(
	a: string[] | undefined | null,
	b: string[] | undefined | null,
): boolean {
	const listA = a ?? [];
	const listB = b ?? [];
	if (listA.length !== listB.length) return false;
	for (let i = 0; i < listA.length; i += 1) {
		if (listA[i] !== listB[i]) return false;
	}
	return true;
}
