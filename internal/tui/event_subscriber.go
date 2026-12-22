package tui

import (
	"fmt"
	"time"
)

type eventSubscriber struct {
	sortSvc SortService

	taskTracker *taskTracker
	taskList    *taskList
	dashboard   *dashboard
	header      *header

	stats jobStats

	deps eventSubscriberDeps
}

type eventSubscriberDeps struct {
	addLog                 func(level, message string)
	addConsoleOutput       func(output string)
	settingsMgrApply       func()
	setManualSearchSortSvc func(svc SortService)
	setSettingsMgrDeps     func(deps settingsManagerDeps)
	getElapsed             func() time.Duration
	loc                    func(id string, template ...map[string]any) string
}

func newEventSubscriber(deps eventSubscriberDeps) eventSubscriber {
	return eventSubscriber{
		deps: deps,
	}
}

func (es *eventSubscriber) setTaskTracker(tt *taskTracker) {
	es.taskTracker = tt
}

func (es *eventSubscriber) setTaskList(tl *taskList) {
	es.taskList = tl
}

func (es *eventSubscriber) setDashboard(d *dashboard) {
	es.dashboard = d
}

func (es *eventSubscriber) setHeader(h *header) {
	es.header = h
}

func (es *eventSubscriber) SetSortService(svc SortService) {
	es.sortSvc = svc
	es.deps.setSettingsMgrDeps(settingsManagerDeps{
		apply: func(s settingsSnapshot) { es.pushSettingsToSortService(s) },
		log:   es.deps.addLog,
	})
	es.deps.settingsMgrApply()
	es.deps.setManualSearchSortSvc(svc)
}

func (es *eventSubscriber) SetEventSubscriber(sub SortEventSubscriber) {
	es.taskTracker.eventSub = sub
}

func (es *eventSubscriber) pushSettingsToSortService(s settingsSnapshot) {
	if es.sortSvc == nil {
		return
	}
	opts := es.sortSvc.LoadOptions()
	opts.DryRun = s.DryRun
	opts.ForceUpdate = s.ForceUpdate
	opts.ForceRefresh = s.ForceRefresh
	opts.MoveFiles = s.MoveFiles
	opts.ScrapeEnabled = s.ScrapeEnabled
	opts.DownloadEnabled = s.DownloadEnabled
	opts.DownloadExtrafanartOverride = s.DownloadExtrafanart
	opts.OrganizeEnabled = s.OrganizeEnabled
	opts.NFOEnabled = s.NFOEnabled
	opts.UpdateMode = s.UpdateMode
	es.sortSvc.SetOptions(opts)
}

func (es *eventSubscriber) UpdateProgress(event SortEvent) {
	taskID := event.MovieID
	if taskID == "" {
		return
	}

	es.taskTracker.updateProgress(es.resolveEvent(event))

	if es.taskList != nil {
		es.taskList.SetTasks(es.taskTracker.tasks, es.taskTracker.taskOrder)
	}

	if event.Message != "" {
		displayMsg := es.eventMessage(event)
		consoleMsg := fmt.Sprintf("[%s] %s", taskID, displayMsg)
		es.deps.addConsoleOutput(consoleMsg)
	}

	switch event.Step {
	case taskStepComplete:
		es.deps.addLog("info", es.eventMessage(event))
	case taskStepFailed:
		es.deps.addLog("error", es.eventMessage(event))
	}
}

func (es *eventSubscriber) eventMessage(event SortEvent) string {
	if event.Code != "" && es.deps.loc != nil {
		return es.deps.loc(event.Code, event.Args)
	}
	return event.Message
}

func (es *eventSubscriber) resolveEvent(event SortEvent) SortEvent {
	if event.Code == "" || es.deps.loc == nil {
		return event
	}
	resolved := event
	resolved.Message = es.deps.loc(event.Code, event.Args)
	resolved.Code = ""
	return resolved
}

func (es *eventSubscriber) UpdateStats(stats jobStats) {
	es.stats = stats

	if es.dashboard != nil {
		es.dashboard.UpdateStats(stats, es.deps.getElapsed())
	}
	if es.header != nil {
		es.header.UpdateStats(stats)
	}
}

func (es *eventSubscriber) Stats() jobStats {
	return es.stats
}
