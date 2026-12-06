import * as m from '$lib/paraglide/messages';
import { untrack } from 'svelte';
import { createQuery, useQueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import { startJob } from '$lib/stores/background-job.svelte';
import { goto } from '$app/navigation';
import {
	setPendingScrape,
	clearPendingScrape,
	buildPendingScrapeSnapshot,
} from '$lib/stores/pending-scrape.svelte';
import { clearManualInputs } from '$lib/stores/manual-inputs-session';
import { createConfigQuery, createProfilesQuery, createScrapersQuery } from '$lib/query/queries';
import { isTerminalStatus } from '$lib/utils/job-progress';
import type {
	ArrayMergeStrategy,
	BatchApplyPlan,
	BrowseResponse,
	FileInfo,
	MediaPolicy,
	MergePreset,
	NFOOutputPolicy,
	OperationMode,
	ProfileResponse,
	ProfileSectionName,
	ScalarMergeStrategy,
	VideoOperation,
} from '$lib/api/types';
import {
	applyPlanSummary,
	applyPreset as applyPlanPreset,
	defaultApplyPlan,
	initialApplyPlan,
	migrateLegacyPlan,
	normalizeApplyPlan,
	projectLegacyPlan,
	setMergeStrategies,
	validateApplyPlan,
} from '$lib/apply-plan';
import {
	BrowseBootstrapCookie,
	encodeBrowseBootstrap,
	type BrowseBootstrap,
} from '$lib/browse-bootstrap';
import {
	STORAGE_KEY_INPUT,
	STORAGE_KEY_OUTPUT,
	STORAGE_KEY_RECURSIVE,
	STORAGE_KEY_SCRAPE_STATE,
	isBrowseInPlaceImplied,
	readInitialSelectedProfileId,
	readStoredPath,
	sameSelection,
	saveStoredPath,
	saveStoredProfile,
} from './browse-helpers';

type BrowseMode = 'scrape' | 'update';
type ScalarStrategy = 'prefer-nfo' | 'prefer-scraper' | 'preserve-existing' | 'fill-missing-only';
type ArrayStrategy = 'merge' | 'replace';

interface BrowseScrapeState {
	version?: 2;
	applyPlan?: BatchApplyPlan | null;
	planMigrationWarning?: string;
	selectedFiles: string[];
	operationMode: BrowseMode;
	operationModeOverride: OperationMode;
	operationModeOverrideTouched: boolean;
	forceRefresh: boolean;
	showScraperSelector: boolean;
	selectedScrapers: string[];
	selectedPreset: string | undefined;
	scalarStrategy: ScalarStrategy;
	arrayStrategy: ArrayStrategy;
	manualScrapeMode: boolean;
	planExpanded?: boolean;
	selectedProfileId?: string;
}

export interface BrowsePageData {
	browseBootstrap?: BrowseBootstrap | null;
	initialPath?: string;
	initialBrowse?: BrowseResponse | null;
}

export interface BrowseStoreOptions {
	data: BrowsePageData;
	returnPath: string;
}

const STORAGE_KEY_PENDING_JOB = 'javinizer_browse_pending_job';
const JOB_SUCCESS_STATUSES = new Set(['completed', 'organized', 'reverted']);

export function createBrowseStore(options: BrowseStoreOptions) {
	const { data, returnPath } = options;

	const browseBootstrap = untrack(() => {
		if (data.browseBootstrap) return data.browseBootstrap;
		if (typeof window !== 'undefined') {
			const ssr = (
				window as unknown as { __JAVINIZER_SSR__?: { browseBootstrap?: BrowseBootstrap | null } }
			).__JAVINIZER_SSR__;
			return ssr?.browseBootstrap ?? null;
		}
		return null;
	});

	const serverInitialPath = untrack(() => data.initialPath ?? '');
	const serverInitialBrowse = untrack(() => data.initialBrowse ?? null);

	let bootstrappedPlan: BatchApplyPlan | null = null;
	if (browseBootstrap?.applyPlan) {
		try {
			bootstrappedPlan = normalizeApplyPlan(browseBootstrap.applyPlan);
		} catch {}
	}

	let selectedFiles: string[] = $state([]);
	let scraping = $state(false);
	let forceRefresh = $state(browseBootstrap?.forceRefresh ?? false);
	let operationMode: BrowseMode = $state('scrape');
	let scanning = $state(false);
	let recursiveScan = $state(false);
	let selectedFolders: string[] = $state([]);
	let triggerScan = $state(0);
	let initialPath = $state(
		returnPath ||
			serverInitialBrowse?.current_path ||
			serverInitialPath ||
			browseBootstrap?.initialPath ||
			'',
	);
	let destinationPath = $state(browseBootstrap?.destinationPath ?? '');
	let showDestinationBrowser = $state(false);
	let tempDestinationPath = $state('');
	let currentBrowserPath = $state('');
	let browserReset = $state(0);
	let activeInitialBrowse = $derived(
		!returnPath && browserReset === 0 ? serverInitialBrowse : null,
	);

	let selectedProfileId = $state(readInitialSelectedProfileId(browseBootstrap));
	let profileChangeSeq = 0;

	const configQuery = createConfigQuery();
	const profilesQuery = createProfilesQuery();
	const scrapersQuery = createScrapersQuery(() => selectedProfileId);
	const queryClient = useQueryClient();
	const cwdQuery = createQuery(() => ({
		queryKey: ['cwd'],
		queryFn: () => apiClient.getCurrentWorkingDirectory(),
		enabled: !initialPath,
	}));

	let profiles = $derived(profilesQuery.data?.profiles ?? []);
	let selectedProfile: ProfileResponse | null = $derived(
		profiles.find((p) => p.id === selectedProfileId || p.slug === selectedProfileId) ?? null,
	);
	let config = $derived(configQuery.data ?? null);
	let availableScrapers = $derived(scrapersQuery.data ?? []);
	let showOfflineEvidence = $state(false);
	let selectedScrapers: string[] = $state(browseBootstrap?.selectedScrapers ?? []);
	let showScraperSelector = $state(browseBootstrap?.showScraperSelector ?? false);
	let scrapersInitialized = $state(
		(browseBootstrap?.selectedScrapers.length ?? 0) > 0 ||
			browseBootstrap?.showScraperSelector === true,
	);

	$effect(() => {
		const scrapers = scrapersQuery.data;
		if (!scrapersInitialized && scrapers && scrapers.length > 0) {
			untrack(() => {
				scrapersInitialized = true;
				selectedScrapers = scrapers.filter((s) => s.enabled).map((s) => s.name);
			});
		}
	});

	$effect(() => {
		if (!profilesQuery.isSuccess || profilesQuery.isFetching || !selectedProfileId) return;
		const match = profiles.find((p) => p.id === selectedProfileId || p.slug === selectedProfileId);
		if (!match) {
			untrack(() => {
				selectedProfileId = '';
				saveStoredProfile('');
				showScraperSelector = false;
				selectedScrapers = [];
				scrapersInitialized = false;
				toastStore.warning(m.browse_profile_missing_fallback(), 5000);
			});
		} else if (match.id !== selectedProfileId) {
			untrack(() => {
				selectedProfileId = match.id;
				saveStoredProfile(match.id);
			});
		}
	});

	let pathInitialized = $state(false);

	$effect(() => {
		if (pathInitialized) return;
		const savedInputPath = readStoredPath(STORAGE_KEY_INPUT);
		const cwd = cwdQuery.data?.path;
		if (!returnPath && serverInitialBrowse?.current_path) {
			currentBrowserPath = serverInitialBrowse.current_path;
			saveStoredPath(STORAGE_KEY_INPUT, currentBrowserPath);
		}
		if (!returnPath && !serverInitialBrowse && !serverInitialPath) {
			initialPath = savedInputPath || initialPath || cwd || '';
		}
		const savedOutputPath = readStoredPath(STORAGE_KEY_OUTPUT);
		if (!destinationPath) {
			destinationPath = savedOutputPath || initialPath;
		}
		if (initialPath || cwd || cwdQuery.isError) {
			pathInitialized = true;
		}
	});

	let selectedPreset: string | undefined = $state(undefined);
	let scalarStrategy: ScalarStrategy = $state('prefer-nfo');
	let arrayStrategy: ArrayStrategy = $state('merge');
	let showOptionsPanel = $state(false);

	function closeOptionsPanel() {
		showOptionsPanel = false;
		queueMicrotask(() => document.getElementById('browse-options-trigger')?.focus());
	}

	function handleOptionsKeydown(event: KeyboardEvent) {
		if (event.key === 'Escape' && showOptionsPanel && !showDestinationBrowser) {
			event.preventDefault();
			closeOptionsPanel();
		}
	}

	let operationModeOverride: OperationMode = $state('organize');
	let operationModeOverrideTouched: boolean = $state(false);
	let manualScrapeMode: boolean = $state(browseBootstrap?.manualScrapeMode ?? false);
	let applyPlan: BatchApplyPlan | null = $state(bootstrappedPlan);
	let selectedVideoOperation: VideoOperation | null = $state(
		bootstrappedPlan?.video_operation ?? null,
	);
	let planInitialized = $state(browseBootstrap !== null);
	let planMigrationWarning: string | undefined = $state(browseBootstrap?.planMigrationWarning);
	let planExpanded = $state(browseBootstrap?.planExpanded ?? true);
	let planErrors = $derived(validateApplyPlan(applyPlan));
	let planSummary = $derived(applyPlan ? applyPlanSummary(applyPlan) : []);
	let planDigest = $derived(
		planSummary.length > 0 ? planSummary.join(' · ') : m.browse_plan_digest_empty(),
	);
	let destinationMatchesSource = $derived.by(() => {
		const plan = applyPlan as BatchApplyPlan | null;
		return (
			plan?.video_operation === 'organize' &&
			selectedFiles.some((file) => {
				const normalized = file.replaceAll('\\', '/');
				return (
					normalized.slice(0, normalized.lastIndexOf('/')) ===
					destinationPath.replaceAll('\\', '/').replace(/\/$/, '')
				);
			})
		);
	});

	let scrapeStateHydrated = $state(false);
	let pendingLegacyState = $state<Partial<BrowseScrapeState> | null>(null);

	$effect(() => {
		if (scrapeStateHydrated) return;
		scrapeStateHydrated = true;
		if (typeof sessionStorage === 'undefined') return;
		try {
			const raw = sessionStorage.getItem(STORAGE_KEY_SCRAPE_STATE);
			if (!raw) return;
			const saved = JSON.parse(raw) as Partial<BrowseScrapeState>;
			if (saved.version === 2) {
				try {
					applyPlan = saved.applyPlan ? normalizeApplyPlan(saved.applyPlan) : null;
					planMigrationWarning = saved.planMigrationWarning;
				} catch {
					applyPlan = null;
					planMigrationWarning = m.apply_plan_warn_saved_unsupported();
				}
				selectedVideoOperation = applyPlan?.video_operation ?? null;
				if (applyPlan?.video_operation === 'organize')
					destinationPath = applyPlan.destination ?? '';
				planInitialized = true;
			} else {
				pendingLegacyState = saved;
			}
			if (Array.isArray(saved.selectedFiles)) selectedFiles = saved.selectedFiles;
			if (saved.operationMode === 'scrape' || saved.operationMode === 'update')
				operationMode = saved.operationMode;
			if (saved.operationModeOverride) operationModeOverride = saved.operationModeOverride;
			if (typeof saved.operationModeOverrideTouched === 'boolean')
				operationModeOverrideTouched = saved.operationModeOverrideTouched;
			if (typeof saved.forceRefresh === 'boolean') forceRefresh = saved.forceRefresh;
			if (typeof saved.showScraperSelector === 'boolean')
				showScraperSelector = saved.showScraperSelector;
			if (
				Array.isArray(saved.selectedScrapers) &&
				saved.selectedScrapers.every((s) => typeof s === 'string')
			) {
				selectedScrapers = saved.selectedScrapers;
				if (saved.showScraperSelector || saved.selectedScrapers.length > 0) {
					scrapersInitialized = true;
				}
			}
			if (saved.selectedPreset !== undefined) selectedPreset = saved.selectedPreset;
			if (saved.scalarStrategy) scalarStrategy = saved.scalarStrategy;
			if (saved.arrayStrategy) arrayStrategy = saved.arrayStrategy;
			if (typeof saved.manualScrapeMode === 'boolean') manualScrapeMode = saved.manualScrapeMode;
			if (typeof saved.planExpanded === 'boolean') planExpanded = saved.planExpanded;
			if (typeof saved.selectedProfileId === 'string')
				selectedProfileId = saved.selectedProfileId.trim();
		} catch {}
	});

	$effect(() => {
		if (!scrapeStateHydrated || !planInitialized) return;
		if (typeof sessionStorage === 'undefined') return;
		const activeProfileId = selectedProfileId.trim();
		const state: BrowseScrapeState = {
			version: 2,
			applyPlan: applyPlan ? normalizeApplyPlan(applyPlan) : null,
			planMigrationWarning,
			selectedFiles,
			operationMode,
			operationModeOverride,
			operationModeOverrideTouched,
			forceRefresh,
			showScraperSelector,
			selectedScrapers,
			selectedPreset,
			scalarStrategy,
			arrayStrategy,
			manualScrapeMode,
			planExpanded,
			...(activeProfileId ? { selectedProfileId: activeProfileId } : {}),
		};
		try {
			sessionStorage.setItem(STORAGE_KEY_SCRAPE_STATE, JSON.stringify(state));
			if (!currentBrowserPath && !activeInitialBrowse) return;
			const bootstrap: BrowseBootstrap = {
				version: 1,
				applyPlan: state.applyPlan ?? null,
				planMigrationWarning,
				initialPath: currentBrowserPath || activeInitialBrowse?.current_path || '',
				destinationPath,
				forceRefresh,
				showScraperSelector,
				selectedScrapers,
				manualScrapeMode,
				planExpanded,
				...(activeProfileId ? { selectedProfileId: activeProfileId } : {}),
			};
			document.cookie = `${BrowseBootstrapCookie}=${encodeBrowseBootstrap(bootstrap)}; Path=/; SameSite=Lax${typeof location !== 'undefined' && location.protocol === 'https:' ? '; Secure' : ''}`;
		} catch {}
	});

	function clearSelection() {
		selectedFiles = [];
		clearPendingScrape();
		clearManualInputs();
	}

	let pendingJobId: string | null = $state(null);
	let launchedFiles: string[] | null = $state(null);
	let completionPoll: ReturnType<typeof setInterval> | null = null;
	let completionPollToken = 0;

	function stopCompletionPoll() {
		completionPollToken += 1;
		if (completionPoll) {
			clearInterval(completionPoll);
			completionPoll = null;
		}
	}

	function clearPendingJob() {
		pendingJobId = null;
		launchedFiles = null;
		try {
			sessionStorage.removeItem(STORAGE_KEY_PENDING_JOB);
		} catch {}
	}

	async function pollJobCompletion(jobId: string) {
		stopCompletionPoll();
		const token = completionPollToken;
		const tick = async () => {
			if (token !== completionPollToken || pendingJobId !== jobId) return;
			try {
				const job = await apiClient.getBatchJob(jobId);
				if (token !== completionPollToken || pendingJobId !== jobId) return;
				const status = job.status?.toLowerCase();
				if (status && JOB_SUCCESS_STATUSES.has(status)) {
					stopCompletionPoll();
					if (
						(job.failed ?? 0) === 0 &&
						launchedFiles &&
						sameSelection(launchedFiles, selectedFiles)
					) {
						clearSelection();
					}
					clearPendingJob();
				} else if (isTerminalStatus(status)) {
					stopCompletionPoll();
					clearPendingJob();
				}
			} catch (err) {
				if (token !== completionPollToken || pendingJobId !== jobId) return;
				const status =
					typeof err === 'object' && err !== null && 'status' in err
						? (err as { status?: number }).status
						: undefined;
				if (status === 404 || status === 410) {
					stopCompletionPoll();
					clearPendingJob();
				}
			}
		};
		void tick();
		completionPoll = setInterval(() => {
			void tick();
		}, 2000);
	}

	$effect(() => {
		if (typeof sessionStorage === 'undefined') return;
		let saved: string | null = null;
		try {
			saved = sessionStorage.getItem(STORAGE_KEY_PENDING_JOB);
		} catch {}
		if (saved && !pendingJobId) {
			try {
				const parsed = JSON.parse(saved) as { jobId: string; launchedFiles?: string[] };
				pendingJobId = parsed.jobId;
				if (Array.isArray(parsed.launchedFiles)) {
					launchedFiles = parsed.launchedFiles;
				}
			} catch {
				pendingJobId = saved;
			}
			if (pendingJobId) {
				void pollJobCompletion(pendingJobId);
			}
		}
	});

	$effect(() => {
		return () => stopCompletionPoll();
	});

	$effect(() => {
		if (!config || !pathInitialized || planInitialized) return;
		if (pendingLegacyState) {
			const saved = pendingLegacyState;
			const impliedInPlace = isBrowseInPlaceImplied(destinationPath, initialPath, config);
			let effectiveOperationMode: OperationMode | undefined;
			if (saved.operationMode !== 'update') {
				const savedOverride = saved.operationModeOverride;
				if (impliedInPlace && (savedOverride === 'organize' || savedOverride === 'in-place'))
					effectiveOperationMode = 'in-place-norenamefolder';
				else
					effectiveOperationMode = saved.operationModeOverrideTouched
						? savedOverride
						: (config.output?.operation_mode as OperationMode | undefined);
			}
			const migrated = migrateLegacyPlan({
				browseMode: saved.operationMode,
				update: saved.operationMode === 'update',
				effectiveOperationMode,
				destination: destinationPath,
				scalarStrategy: saved.scalarStrategy,
				arrayStrategy: saved.arrayStrategy,
			});
			applyPlan = migrated.plan;
			selectedVideoOperation = migrated.plan?.video_operation ?? null;
			planMigrationWarning = migrated.warning;
			pendingLegacyState = null;
		} else {
			applyPlan = initialApplyPlan(
				config.output?.operation_mode as OperationMode | undefined,
				destinationPath,
			);
			selectedVideoOperation = applyPlan?.video_operation ?? null;
		}
		planInitialized = true;
	});

	$effect(() => {
		if (!selectedVideoOperation) {
			applyPlan = null;
			return;
		}
		if (!applyPlan || applyPlan.video_operation !== selectedVideoOperation) {
			applyPlan = defaultApplyPlan(selectedVideoOperation, destinationPath);
			planMigrationWarning = undefined;
		}
	});

	$effect(() => {
		if (
			applyPlan?.video_operation === 'organize' &&
			applyPlan.destination !== destinationPath.trim()
		) {
			applyPlan = normalizeApplyPlan({ ...applyPlan, destination: destinationPath });
		}
	});

	function setNFOOutput(value: NFOOutputPolicy) {
		if (applyPlan) applyPlan = normalizeApplyPlan({ ...applyPlan, nfo_output: value });
	}
	function setMediaPolicy(value: MediaPolicy) {
		if (applyPlan) applyPlan = normalizeApplyPlan({ ...applyPlan, media_policy: value });
	}
	function choosePreset(value: MergePreset) {
		if (applyPlan) applyPlan = applyPlanPreset(applyPlan, value);
	}
	function chooseScalar(value: ScalarMergeStrategy) {
		if (applyPlan?.merge)
			applyPlan = setMergeStrategies(applyPlan, value, applyPlan.merge.array_strategy);
	}
	function chooseArray(value: ArrayMergeStrategy) {
		if (applyPlan?.merge)
			applyPlan = setMergeStrategies(applyPlan, applyPlan.merge.scalar_strategy, value);
	}

	try {
		if (sessionStorage.getItem(STORAGE_KEY_RECURSIVE) === 'true') {
			recursiveScan = true;
		}
	} catch {}

	$effect(() => {
		recursiveScan;
		try {
			sessionStorage.setItem(STORAGE_KEY_RECURSIVE, String(recursiveScan));
		} catch {}
	});

	function handleFileSelect(files: string[]) {
		selectedFiles = files;
	}

	function handleBrowserPathChange(path: string) {
		currentBrowserPath = path;
		saveStoredPath(STORAGE_KEY_INPUT, path);
	}

	function profileSectionLabel(section: ProfileSectionName): string {
		switch (section) {
			case 'file_matching':
				return m.profile_section_file_matching();
			case 'metadata':
				return m.profile_section_metadata();
			case 'output':
				return m.profile_section_output();
			case 'scrapers':
				return m.profile_section_scrapers();
			default:
				return section;
		}
	}

	async function handleProfileChange(nextId: string) {
		const seq = ++profileChangeSeq;
		const trimmedId = nextId.trim();
		if (!trimmedId) {
			selectedProfileId = '';
			saveStoredProfile('');
			showScraperSelector = false;
			scrapersInitialized = true;
			try {
				const scrapers = await queryClient.fetchQuery({
					queryKey: ['scrapers'],
					queryFn: () => apiClient.getScrapers(),
					staleTime: 0,
				});
				if (seq !== profileChangeSeq || selectedProfileId !== '') return;
				selectedScrapers = scrapers.filter((s) => s.enabled).map((s) => s.name);
			} catch {}
			return;
		}

		const profile = profiles.find((p) => p.id === trimmedId || p.slug === trimmedId) ?? null;
		const resolvedId = profile ? profile.id : trimmedId;
		selectedProfileId = resolvedId;
		saveStoredProfile(resolvedId);

		if (profile) {
			const nextSource = profile.source_dir?.trim();
			if (nextSource) {
				initialPath = nextSource;
				currentBrowserPath = '';
				selectedFolders = [];
				triggerScan = 0;
				browserReset++;
				pathInitialized = true;
			}

			const nextDest = profile.destination_dir?.trim() ?? '';
			if (nextDest) {
				destinationPath = nextDest;
			}

			if (profile.default_apply_plan) {
				try {
					let nextPlan = normalizeApplyPlan(profile.default_apply_plan);
					if (nextPlan.video_operation === 'organize') {
						if (nextDest && nextPlan.destination !== nextDest) {
							nextPlan = normalizeApplyPlan({ ...nextPlan, destination: nextDest });
						} else if (!nextDest && nextPlan.destination) {
							destinationPath = nextPlan.destination;
						}
					}
					selectedVideoOperation = nextPlan.video_operation;
					applyPlan = nextPlan;
					planMigrationWarning = undefined;
					planInitialized = true;
				} catch {}
			} else if (nextDest && applyPlan?.video_operation === 'organize') {
				applyPlan = normalizeApplyPlan({ ...applyPlan, destination: nextDest });
			}
		}

		const hasProfileScrapers = Boolean(
			profile?.selected_scrapers && profile.selected_scrapers.length > 0,
		);
		if (hasProfileScrapers && profile) {
			selectedScrapers = [...profile.selected_scrapers];
			showScraperSelector = true;
			scrapersInitialized = true;
		} else {
			showScraperSelector = false;
			scrapersInitialized = true;
		}

		try {
			const scrapers = await queryClient.fetchQuery({
				queryKey: ['scrapers', resolvedId],
				queryFn: () => apiClient.getScrapers(resolvedId),
				staleTime: 0,
			});
			if (seq !== profileChangeSeq || selectedProfileId !== resolvedId) return;
			if (!hasProfileScrapers) {
				selectedScrapers = scrapers.filter((s) => s.enabled).map((s) => s.name);
			}
		} catch {}
	}

	async function handleScan(
		path: string,
		recursive: boolean,
		visibleFiles: FileInfo[],
		filter: string = '',
		folders: string[] = [],
	) {
		if (!path.trim()) return;

		const activeProfileId = selectedProfileId.trim();
		scanning = true;
		try {
			if (recursive && folders.length > 0) {
				const scanPromises = folders.map((folderPath) =>
					apiClient.scan({
						path: folderPath,
						recursive: true,
						filter: filter || undefined,
						...(activeProfileId ? { profile_id: activeProfileId } : {}),
					}),
				);
				const settled = await Promise.allSettled(scanPromises);
				const seenPaths = new Set<string>();
				const allMatched: string[] = [];
				const failedFolders: string[] = [];
				let fulfilledCount = 0;
				for (let i = 0; i < settled.length; i++) {
					const result = settled[i];
					if (result.status === 'fulfilled') {
						fulfilledCount++;
						for (const f of result.value.files) {
							if (f.matched && !f.is_dir && !seenPaths.has(f.path)) {
								seenPaths.add(f.path);
								allMatched.push(f.path);
							}
						}
					} else {
						failedFolders.push(folders[i]);
					}
				}
				if (allMatched.length > 0) {
					selectedFiles = [...new Set([...selectedFiles, ...allMatched])];
					toastStore.success(
						failedFolders.length > 0
							? m.browse_added_files_folders({
									fileCount: allMatched.length,
									folderCount: fulfilledCount,
									failed: failedFolders.length,
								})
							: m.browse_added_files_folders_no_failed({
									fileCount: allMatched.length,
									folderCount: fulfilledCount,
								}),
						3000,
					);
				} else if (failedFolders.length === folders.length) {
					toastStore.error(m.browse_scan_failed_all({ count: failedFolders.length }), 5000);
				} else {
					toastStore.warning(m.browse_no_files_folders(), 5000);
				}
			} else {
				const response = await apiClient.scan({
					path,
					recursive,
					filter: recursive ? filter : undefined,
					...(activeProfileId ? { profile_id: activeProfileId } : {}),
				});

				let matchedFiles: string[];
				if (recursive) {
					matchedFiles = response.files.filter((f) => f.matched && !f.is_dir).map((f) => f.path);
				} else {
					const visibleFilePaths = new Set(visibleFiles.map((f) => f.path));
					matchedFiles = response.files
						.filter((f) => f.matched && !f.is_dir && visibleFilePaths.has(f.path))
						.map((f) => f.path);
				}

				if (matchedFiles.length > 0) {
					selectedFiles = [...new Set([...selectedFiles, ...matchedFiles])];
					const scanType = recursive
						? m.browse_scan_type_recursive()
						: m.browse_scan_type_current();
					toastStore.success(
						recursive && filter
							? m.browse_added_files_filtered({
									fileCount: matchedFiles.length,
									filter,
									scanType,
								})
							: m.browse_added_files_single_folder({ fileCount: matchedFiles.length, scanType }),
						3000,
					);
				} else {
					if (!recursive) {
						const totalMatched = response.files.filter((f) => f.matched && !f.is_dir).length;
						if (totalMatched > 0) {
							toastStore.warning(m.browse_no_files_filter_match({ count: totalMatched }), 5000);
							return;
						}
					}
					toastStore.warning(
						recursive
							? filter
								? m.browse_no_files_recursive({ filter })
								: m.browse_no_files_no_filter_subfolder()
							: filter
								? m.browse_no_files_current({ filter })
								: m.browse_no_files_no_filter(),
						5000,
					);
				}
			}
		} catch (error) {
			toastStore.error(error instanceof Error ? error.message : m.browse_scan_dir_failed(), 5000);
		} finally {
			scanning = false;
		}
	}

	function continueToManual() {
		if (selectedFiles.length === 0 || !applyPlan || planErrors.length > 0) return;
		const activeProfileId = selectedProfileId.trim();
		const effectiveShowScrapers =
			showScraperSelector || (selectedProfile?.selected_scrapers?.length ?? 0) > 0;
		const effectiveScrapers = showScraperSelector
			? selectedScrapers
			: selectedProfile?.selected_scrapers?.length
				? [...selectedProfile.selected_scrapers]
				: [];
		setPendingScrape(
			buildPendingScrapeSnapshot({
				files: selectedFiles,
				applyPlan: normalizeApplyPlan(applyPlan),
				migrationWarning: planMigrationWarning,
				showScraperSelector: effectiveShowScrapers,
				selectedScrapers: effectiveScrapers,
				force: forceRefresh,
				...(activeProfileId ? { profileId: activeProfileId } : {}),
			}),
		);
		void goto('/manual');
	}

	async function startBatchScrape() {
		if (selectedFiles.length === 0 || !applyPlan || planErrors.length > 0) return;
		const plan = normalizeApplyPlan(applyPlan);
		const legacy = projectLegacyPlan(plan);
		const isUpdateMode = plan.video_operation === 'leave-in-place';
		const activeProfileId = selectedProfileId.trim();
		const effectiveSelectedScrapers = showScraperSelector
			? selectedScrapers
			: selectedProfile?.selected_scrapers?.length
				? selectedProfile.selected_scrapers
				: undefined;
		scraping = true;
		try {
			const response = await apiClient.batchScrape({
				files: selectedFiles,
				...(showOfflineEvidence ? { show_offline_evidence: true } : {}),
				...(activeProfileId ? { profile_id: activeProfileId } : {}),
				strict: false,
				force: forceRefresh,
				...legacy,
				apply_plan: plan,
				selected_scrapers: effectiveSelectedScrapers,
			});
			showOfflineEvidence = false;
			startJob(response.job_id);
			launchedFiles = [...selectedFiles];
			pendingJobId = response.job_id;
			try {
				sessionStorage.setItem(
					STORAGE_KEY_PENDING_JOB,
					JSON.stringify({ jobId: response.job_id, launchedFiles }),
				);
			} catch {}
			void pollJobCompletion(response.job_id);
			void queryClient.invalidateQueries({ queryKey: ['batch-jobs'] });

			toastStore.success(
				isUpdateMode
					? m.browse_updating_started({ count: selectedFiles.length })
					: m.browse_scraping_started({ count: selectedFiles.length }),
				5000,
			);
		} catch (error) {
			const errorMessage = error instanceof Error ? error.message : m.browse_batch_failed_generic();
			toastStore.error(errorMessage, 7000);
		} finally {
			scraping = false;
		}
	}

	function openDestinationBrowser() {
		tempDestinationPath = destinationPath;
		showDestinationBrowser = true;
	}

	function handleDestinationSelect(_files: string[]) {}

	function handleDestinationPathChange(path: string) {
		tempDestinationPath = path;
	}

	function confirmDestination() {
		destinationPath = tempDestinationPath;
		saveStoredPath(STORAGE_KEY_OUTPUT, tempDestinationPath);
		showDestinationBrowser = false;
	}

	function cancelDestination() {
		showDestinationBrowser = false;
	}

	async function resetDirectories() {
		try {
			const response = await apiClient.getCurrentWorkingDirectory();
			try {
				localStorage.removeItem(STORAGE_KEY_INPUT);
			} catch {}
			try {
				localStorage.removeItem(STORAGE_KEY_OUTPUT);
			} catch {}
			currentBrowserPath = '';
			triggerScan = 0;
			selectedFolders = [];
			browserReset++;
			initialPath = response.path;
			destinationPath = response.path;
		} catch {
			toastStore.error(m.browse_get_cwd_failed());
		}
	}

	return {
		get selectedFiles() {
			return selectedFiles;
		},
		set selectedFiles(v: string[]) {
			selectedFiles = v;
		},
		get scraping() {
			return scraping;
		},
		get forceRefresh() {
			return forceRefresh;
		},
		set forceRefresh(v: boolean) {
			forceRefresh = v;
		},
		get scanning() {
			return scanning;
		},
		get recursiveScan() {
			return recursiveScan;
		},
		set recursiveScan(v: boolean) {
			recursiveScan = v;
		},
		get selectedFolders() {
			return selectedFolders;
		},
		set selectedFolders(v: string[]) {
			selectedFolders = v;
		},
		get triggerScan() {
			return triggerScan;
		},
		set triggerScan(v: number) {
			triggerScan = v;
		},
		get initialPath() {
			return initialPath;
		},
		get destinationPath() {
			return destinationPath;
		},
		set destinationPath(v: string) {
			destinationPath = v;
		},
		get showDestinationBrowser() {
			return showDestinationBrowser;
		},
		get tempDestinationPath() {
			return tempDestinationPath;
		},
		get browserReset() {
			return browserReset;
		},
		get activeInitialBrowse() {
			return activeInitialBrowse;
		},
		get selectedProfileId() {
			return selectedProfileId;
		},
		get profiles() {
			return profiles;
		},
		get selectedProfile() {
			return selectedProfile;
		},
		get config() {
			return config;
		},
		get availableScrapers() {
			return availableScrapers;
		},
		get showOfflineEvidence() {
			return showOfflineEvidence;
		},
		set showOfflineEvidence(v: boolean) {
			showOfflineEvidence = v;
		},
		get selectedScrapers() {
			return selectedScrapers;
		},
		set selectedScrapers(v: string[]) {
			selectedScrapers = v;
		},
		get showScraperSelector() {
			return showScraperSelector;
		},
		set showScraperSelector(v: boolean) {
			showScraperSelector = v;
		},
		get pathInitialized() {
			return pathInitialized;
		},
		get showOptionsPanel() {
			return showOptionsPanel;
		},
		set showOptionsPanel(v: boolean) {
			showOptionsPanel = v;
		},
		get manualScrapeMode() {
			return manualScrapeMode;
		},
		set manualScrapeMode(v: boolean) {
			manualScrapeMode = v;
		},
		get applyPlan() {
			return applyPlan;
		},
		get selectedVideoOperation() {
			return selectedVideoOperation;
		},
		set selectedVideoOperation(v: VideoOperation | null) {
			selectedVideoOperation = v;
		},
		get planMigrationWarning() {
			return planMigrationWarning;
		},
		get planExpanded() {
			return planExpanded;
		},
		set planExpanded(v: boolean) {
			planExpanded = v;
		},
		get planErrors() {
			return planErrors;
		},
		get planSummary() {
			return planSummary;
		},
		get planDigest() {
			return planDigest;
		},
		get destinationMatchesSource() {
			return destinationMatchesSource;
		},
		closeOptionsPanel,
		handleOptionsKeydown,
		clearSelection,
		setNFOOutput,
		setMediaPolicy,
		choosePreset,
		chooseScalar,
		chooseArray,
		handleFileSelect,
		handleBrowserPathChange,
		profileSectionLabel,
		handleProfileChange,
		handleScan,
		continueToManual,
		startBatchScrape,
		openDestinationBrowser,
		handleDestinationSelect,
		handleDestinationPathChange,
		confirmDestination,
		cancelDestination,
		resetDirectories,
	};
}
