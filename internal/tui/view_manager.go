package tui

type viewManager struct {
	current  viewMode
	previous viewMode
}

func newViewManager() viewManager {
	return viewManager{
		current:  viewBrowser,
		previous: viewBrowser,
	}
}

func (vm *viewManager) currentView() viewMode {
	return vm.current
}

func (vm *viewManager) switchTo(view viewMode) {
	if view == vm.current {
		return
	}
	if !isValidView(view) {
		return
	}
	vm.previous = vm.current
	vm.current = view
}

func (vm *viewManager) cycle() {
	next := (vm.current + 1) % viewModeCount
	if next == viewHelp {
		next = viewBrowser
	}
	vm.previous = vm.current
	vm.current = next
}

func (vm *viewManager) toggleHelp() {
	if vm.current == viewHelp {
		vm.current = vm.previous
	} else {
		vm.previous = vm.current
		vm.current = viewHelp
	}
}
