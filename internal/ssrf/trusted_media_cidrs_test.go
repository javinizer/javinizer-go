package ssrf

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrustedMediaCIDRsFromEnvAndCheckURL(t *testing.T) {
	t.Setenv(TrustedMediaCIDRsEnv, "10.0.3.0/24, invalid")
	cidrs, invalid := TrustedMediaCIDRsFromEnv()
	require.Len(t, cidrs, 1)
	assert.Equal(t, "10.0.3.0/24", cidrs[0].String())
	assert.Equal(t, []string{"invalid"}, invalid)

	restore := setLookupIPForTest(func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.3.69")}, nil
	})
	defer restore()

	assert.Error(t, CheckURL("https://awsimgsrc.dmm.co.jp/a.jpg"))
	assert.NoError(t, CheckURLWithAllowedCIDRs("https://awsimgsrc.dmm.co.jp/a.jpg", cidrs))

	otherRestore := setLookupIPForTest(func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.4.1")}, nil
	})
	defer otherRestore()
	assert.Error(t, CheckURLWithAllowedCIDRs("https://awsimgsrc.dmm.co.jp/a.jpg", cidrs))
}
