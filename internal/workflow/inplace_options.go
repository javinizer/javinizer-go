package workflow

import (
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

func normalizeInPlaceLinkMode(cmd ApplyCmd) ApplyCmd {
	if cmd.OperationMode == operationmode.OperationModeInPlace || cmd.OperationMode == operationmode.OperationModeInPlaceNoRenameFolder {
		cmd.Organize.LinkMode = organizer.LinkModeNone
	}
	return cmd
}
