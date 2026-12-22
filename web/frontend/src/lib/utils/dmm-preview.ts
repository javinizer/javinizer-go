type dmmHost = 'awsimgsrc.dmm.com/dig' | 'awsimgsrc.dmm.co.jp/pics_dig' | 'pics.dmm.co.jp';

const dmmAsset =
	/^https:\/\/(awsimgsrc\.dmm\.com\/dig|awsimgsrc\.dmm\.co\.jp\/pics_dig|pics\.dmm\.co\.jp)\/(digital\/(?:video|amateur)|mono\/movie(?:\/adult)?)\/([a-zA-Z0-9_]+)\/\3(ps|pl|jp|jp-\d+|-\d+)\.jpg$/;

const fallbackOrder: Record<dmmHost, dmmHost[]> = {
	'awsimgsrc.dmm.com/dig': ['awsimgsrc.dmm.co.jp/pics_dig', 'pics.dmm.co.jp'],
	'awsimgsrc.dmm.co.jp/pics_dig': ['awsimgsrc.dmm.com/dig', 'pics.dmm.co.jp'],
	'pics.dmm.co.jp': ['awsimgsrc.dmm.com/dig', 'awsimgsrc.dmm.co.jp/pics_dig'],
};

function buildDmmAssetUrl(host: dmmHost, category: string, id: string, suffix: string): string {
	const mappedCategory =
		category === 'mono/movie' || category === 'mono/movie/adult'
			? host === 'pics.dmm.co.jp'
				? 'mono/movie/adult'
				: 'mono/movie'
			: category;
	return `https://${host}/${mappedCategory}/${id}/${id}${suffix}.jpg`;
}

function buildPreviewCandidates(original: string): string[] | null {
	let proxy: URL;
	try {
		proxy = new URL(original, document.baseURI);
	} catch {
		return null;
	}
	if (proxy.pathname !== '/api/v1/temp/image') return null;
	const match = dmmAsset.exec(proxy.searchParams.get('url') ?? '');
	if (!match) return null;
	const [, host, category, id, suffix] = match;
	if (category === 'mono/movie/adult' && host !== 'pics.dmm.co.jp') return null;
	if (category === 'mono/movie' && host === 'pics.dmm.co.jp') return null;

	const candidates = [proxy.href];
	for (const alternate of fallbackOrder[host as dmmHost]) {
		const next = new URL(proxy.href);
		next.searchParams.set('url', buildDmmAssetUrl(alternate, category, id, suffix));
		candidates.push(next.href);
	}
	return candidates;
}

export function retryDmmPreview(image: Element, original: string | undefined): boolean {
	if (!original) return false;
	const candidates = buildPreviewCandidates(original);
	if (!candidates) return false;
	const currentSrc = image.getAttribute('src');
	if (!currentSrc) return false;
	let currentHref: string;
	try {
		currentHref = new URL(currentSrc, document.baseURI).href;
	} catch {
		return false;
	}
	const idx = candidates.indexOf(currentHref);
	if (idx < 0 || idx >= candidates.length - 1) return false;
	image.setAttribute('src', candidates[idx + 1]);
	return true;
}

const placeholderSvg = (label: string, width: number, height: number) =>
	`data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='${width}' height='${height}' fill='%23374151'%3E%3Crect width='${width}' height='${height}'/%3E%3Ctext x='50%25' y='50%25' dominant-baseline='middle' text-anchor='middle' fill='%239CA3AF' font-family='system-ui' font-size='14'%3E${label}%3C/text%3E%3C/svg%3E`;

export const PLACEHOLDER_POSTER_SVG = placeholderSvg('No Poster', 300, 450);
export const PLACEHOLDER_COVER_SVG = placeholderSvg('No Cover', 400, 225);
export const PLACEHOLDER_IMAGE_SVG = placeholderSvg('No Image', 200, 300);
