//go:build !desktop

package desktop

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRun_StubErrorWhenNotDesktopTag(t *testing.T) {
	require.Error(t, Run(Options{ConfigFile: "configs/config.yaml"}))
}
