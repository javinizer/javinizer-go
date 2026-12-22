package r18devdump

import (
	"errors"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

func logUploadFailure(kind string, err error) {
	entry := logging.WithField("error_kind", kind)
	var batchErr *r18devdump.ImportBatchError
	if errors.As(err, &batchErr) {
		entry.WithField("batch_error", batchErr.Error()).Warn("r18dev dump upload failed")
		return
	}
	entry.Warn("r18dev dump upload failed; see dump status for details")
}
