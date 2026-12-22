package tui

import "github.com/javinizer/javinizer-go/internal/models"

type browserController struct {
	state   *browserState
	browser *browser

	deps browserControllerDeps
}

type browserControllerDeps struct {
	setSortSvcDestPath func(path string)
}

func newBrowserController(deps browserControllerDeps) browserController {
	return browserController{
		deps: deps,
	}
}

func (bc *browserController) setBrowserState(bs *browserState) {
	bc.state = bs
}

func (bc *browserController) setBrowser(b *browser) {
	bc.browser = b
}

func (bc *browserController) SetFiles(files []fileItem) {
	bc.state.files = files
	if bc.browser != nil {
		bc.browser.SetItems(files)
	}
}

func (bc *browserController) SetSourcePath(path string) {
	bc.state.setSourcePath(path)
	if bc.browser != nil {
		bc.browser.SetSourcePath(path)
	}
}

func (bc *browserController) SetDestPath(path string) {
	bc.state.setDestPath(path)
	bc.deps.setSortSvcDestPath(path)
	if bc.browser != nil {
		bc.browser.SetDestPath(path)
	}
}

func (bc *browserController) ToggleFileSelection(path string) {
	bc.state.toggleFileSelection(path)
	if bc.browser != nil {
		bc.browser.ToggleSelection(path)
	}
}

func (bc *browserController) SetMatchResults(matches map[string]models.FileMatchInfo) {
	bc.state.matchResults = matches
}
