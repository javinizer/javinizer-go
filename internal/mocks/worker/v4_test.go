package workermocks

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMockBatchJobInterfaceV4(t *testing.T) {
	m := NewMockBatchJobInterface(t)
	require.NotNil(t, m)
	_ = m.EXPECT()
}
