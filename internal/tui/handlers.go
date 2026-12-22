package tui

func handleSortEvent(tasks map[string]*taskState, event SortEvent) map[string]*taskState {
	taskID := event.MovieID
	if taskID == "" {
		return tasks
	}

	newTasks := make(map[string]*taskState)
	for id, task := range tasks {
		if id == taskID {
			updatedTask := *task
			updatedTask.Phase = event.Phase
			updatedTask.Step = event.Step
			updatedTask.Progress = event.Progress
			updatedTask.Message = event.Message
			updatedTask.UpdatedAt = event.Timestamp
			newTasks[id] = &updatedTask
		} else {
			newTasks[id] = task
		}
	}

	if _, exists := newTasks[taskID]; !exists {
		newTasks[taskID] = &taskState{
			ID:        taskID,
			Phase:     event.Phase,
			Step:      event.Step,
			Progress:  event.Progress,
			Message:   event.Message,
			UpdatedAt: event.Timestamp,
		}
	}

	return newTasks
}

func calculateStats(tasks map[string]*taskState) jobStats {
	stats := jobStats{
		Total: len(tasks),
	}

	for _, task := range tasks {
		switch task.Step {
		case sortStepComplete:
			stats.success++
		case sortStepFailed:
			stats.Failed++
		default:
			if task.Progress > 0 {
				stats.Running++
			} else {
				stats.Pending++
			}
		}
	}

	if stats.Total > 0 {
		stats.OverallProgress = float64(stats.success+stats.Failed) / float64(stats.Total)
	}

	return stats
}
