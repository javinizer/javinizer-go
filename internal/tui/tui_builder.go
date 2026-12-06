package tui

import (
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
)

func wireModel(m *Model) {
	m.processingCtl = newProcessingController(processingControllerDeps{
		addLog:       m.AddLog,
		browserState: func() browserState { return m.browserState },
		setStartTime: func(t time.Time) { m.startTime = t },
		loc:          m.loc,
		plural: func(id string, count interface{}, template ...map[string]any) string {
			if m.localizer == nil {
				return id
			}
			return m.localizer.Plural(id, count, template...)
		},
	})
	m.browserCtl = newBrowserController(browserControllerDeps{
		setSortSvcDestPath: func(path string) {
			if m.eventSub.sortSvc != nil {
				opts := m.eventSub.sortSvc.LoadOptions()
				opts.DestPath = path
				m.eventSub.sortSvc.SetOptions(opts)
			}
		},
	})
	m.eventSub = newEventSubscriber(eventSubscriberDeps{
		addLog:                 m.AddLog,
		addConsoleOutput:       m.AddConsoleOutput,
		settingsMgrApply:       m.settingsMgr.apply,
		setManualSearchSortSvc: func(svc SortService) { m.manualSearch.deps.SortSvc = svc },
		setSettingsMgrDeps:     func(deps settingsManagerDeps) { m.settingsMgr.deps = deps },
		getElapsed:             func() time.Duration { return time.Since(m.startTime) },
		loc:                    m.loc,
	})

	m.processingCtl.setTaskTracker(&m.taskTracker)
	m.browserCtl.setBrowserState(&m.browserState)
	m.eventSub.setTaskTracker(&m.taskTracker)

	m.manualSearch = newManualSearchModal(manualSearchDeps{
		AddLog:          m.AddLog,
		OrganizeEnabled: func() bool { return m.settingsMgr.get().OrganizeEnabled },
		NFOEnabled:      func() bool { return m.settingsMgr.get().NFOEnabled },
		SetCurrentView:  func(v viewMode) { m.viewMgr.switchTo(v) },
		Width:           func() int { return m.width },
		Height:          func() int { return m.height },
	})
	m.actressMerge = newActressMergeModal(actressMergeDeps{
		AddLog: m.AddLog,
		ActressRepo: func() database.ActressRepositoryInterface {
			return m.actressRepo
		},
		Width:  func() int { return m.width },
		Height: func() int { return m.height },
	})
	m.folderPicker = newFolderPickerModal(folderPickerDeps{
		AddLog:        m.AddLog,
		SetDestPath:   m.SetDestPath,
		SetSourcePath: m.SetSourcePath,
		Width:         func() int { return m.width },
		Height:        func() int { return m.height },
	})

	m.header = newHeader()
	m.browser = newBrowser()
	m.taskList = newTaskList()
	m.console = newConsole()
	m.dashboard = newDashboard()
	m.logViewer = newLogViewer()
	m.settingsView = newSettingsView()
	m.helpView = newHelpView()

	m.browserCtl.setBrowser(m.browser)
	m.eventSub.setTaskList(m.taskList)
	m.eventSub.setDashboard(m.dashboard)
	m.eventSub.setHeader(m.header)
}
