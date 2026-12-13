package commandutil

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/profile"
)

func TestProfileScrapersFlag(t *testing.T) {
	p := &profile.Profile{SelectedScrapers: []string{"dmm"}}
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{"inherit", nil, []string{"dmm"}},
		{"clear", []string{"--scrapers="}, []string{}},
		{"override", []string{"--scrapers=r18dev,dmm"}, []string{"r18dev", "dmm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().StringSlice("scrapers", nil, "")
			require.NoError(t, cmd.ParseFlags(tc.args))
			requested := ScrapersFlag(cmd)
			got := p.ResolveSelectedScrapers(requested)
			require.Equal(t, tc.want, got)
			if len(got) > 0 {
				got[0] = "changed"
			}
			require.Equal(t, tc.want, p.ResolveSelectedScrapers(requested))
		})
	}
	require.Nil(t, (*profile.Profile)(nil).ResolveSelectedScrapers(nil))
}
