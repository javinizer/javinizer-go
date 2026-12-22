//go:build !linux && !darwin && !windows

package fsutil

import (
	"fmt"
)

func vacateLinkObjectOsFs(name, _ string) error {
	return fmt.Errorf("%w: no atomic object-level no-replace rename for the link-object vacate %s on this platform", ErrPublishNoReplaceUnsupported, name)
}
