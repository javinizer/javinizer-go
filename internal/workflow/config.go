package workflow

import (
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

type downloadToggles struct {
	Poster      bool
	Cover       bool
	Extrafanart bool
	Trailer     bool
}

// PreviewPathConfig holds only the organizer fields the preview orchestrator reads for path computation.
type PreviewPathConfig struct {
	organizer.MediaFormatConfig
}

// StrategyResolverFunc creates an OperationStrategy for the given operation mode.
type StrategyResolverFunc func(operationMode operationmode.OperationMode) organizer.OperationStrategy

// PreviewConfig groups the workflow-level configuration fields that the preview orchestrator consumes.
type PreviewConfig struct {
	PathCfg                     PreviewPathConfig
	ResolveStrategy             StrategyResolverFunc
	ResolveForcedRenameStrategy StrategyResolverFunc
	NFOEnabled                  bool
	NFOPerFile                  bool
	DisplayTitle                string
	OpMode                      operationmode.OperationMode
	MaxPathLength               int
	UseCreditedName             bool
	Downloads                   downloadToggles
}

// ApplyConfig groups the workflow-level configuration fields that the apply orchestrator consumes.
type ApplyConfig struct {
	NFONameCfg   nfo.NFONameConfig
	DisplayTitle string
}
