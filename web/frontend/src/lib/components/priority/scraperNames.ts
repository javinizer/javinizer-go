export function formatScraperName(name: string): string {
	switch (name) {
		case 'dmm':
			return 'DMM/Fanza';
		case 'libredmm':
			return 'LibreDMM (Fanza, MGStage, SOD, FC2)';
		case 'r18dev':
			return 'R18.dev';
		case 'javlibrary':
			return 'JavLibrary';
		case 'javdb':
			return 'JavDB';
		case 'javbus':
			return 'JavBus';
		case 'jav321':
			return 'Jav321';
		case 'tokyohot':
			return 'Tokyo-Hot';
		case 'aventertainment':
			return 'AV Entertainment';
		case 'dlgetchu':
			return 'DLGetchu';
		case 'caribbeancom':
			return 'Caribbeancom';
		case 'mgstage':
			return 'MGStage';
		case 'fc2':
			return 'FC2';
		case 'javstash':
			return 'JAVStash';
		case 'xcity':
			return 'XCITY';
		case 'avchannel':
			return 'AV Channel';
		default:
			return name;
	}
}
