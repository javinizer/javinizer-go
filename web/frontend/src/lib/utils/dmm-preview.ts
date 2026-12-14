const dmmAsset =
	/^https:\/\/(awsimgsrc\.dmm\.com\/dig|awsimgsrc\.dmm\.co\.jp\/pics_dig|pics\.dmm\.co\.jp)(\/digital\/video\/([a-zA-Z0-9_]+)\/\3(?:ps|pl|jp-\d+)\.jpg)$/;

export function retryDmmPreview(image: Element, original: string | undefined): boolean {
	if (!original || image.getAttribute('src') !== original) return false;
	let proxy: URL;
	try {
		proxy = new URL(original, document.baseURI);
	} catch {
		return false;
	}
	if (proxy.pathname !== '/api/v1/temp/image') return false;
	const match = dmmAsset.exec(proxy.searchParams.get('url') ?? '');
	if (!match) return false;
	const alternate =
		match[1] === 'awsimgsrc.dmm.com/dig' ? 'awsimgsrc.dmm.co.jp/pics_dig' : 'awsimgsrc.dmm.com/dig';
	proxy.searchParams.set('url', `https://${alternate}${match[2]}`);
	image.setAttribute('src', proxy.href);
	return true;
}
