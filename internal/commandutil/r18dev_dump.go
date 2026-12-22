package commandutil

import (
	"fmt"
	"io"
	"os"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

// DefaultR18DevDumpPath is the sidecar SQLite path used when the config leaves the path empty.
const DefaultR18DevDumpPath = "data/r18dev/r18dev_dump.db"

// OpenR18DevDumpLookup opens the local r18.dev dump sidecar described by cfg.
func OpenR18DevDumpLookup(cfg *config.Config) (models.R18DevDumpLookup, io.Closer, error) {
	if cfg == nil {
		return nil, nil, nil
	}
	rc := cfg.Metadata.R18DevDump
	if !rc.Enabled {
		return nil, nil, nil
	}
	path := rc.Path
	if path == "" {
		path = DefaultR18DevDumpPath
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			logging.Debugf("R18.dev dump lookup: %s not present, using HTTP fallback", path)
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("r18.dev dump lookup disabled: cannot stat %s: %w", path, err)
	}
	store, err := r18devdump.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("r18.dev dump lookup disabled: failed to open %s: %w", path, err)
	}
	logging.Infof("R18.dev dump lookup enabled: %s", path)
	return store, store, nil
}
