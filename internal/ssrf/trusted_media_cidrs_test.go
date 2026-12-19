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

func TestValidateConfigTrustedMediaCIDRs(t *testing.T) {
	assert.NoError(t, ValidateConfigTrustedMediaCIDRs(nil))
	assert.NoError(t, ValidateConfigTrustedMediaCIDRs([]string{"10.0.3.0/24", "198.18.0.0/15", "10.0.3.64", "fc00::/7"}))

	for _, invalid := range [][]string{
		{""},
		{"   "},
		{"10.0.3.0/24, 198.18.0.0/15"},
		{"not-a-cidr"},
		{"127.0.0.1/32"},
		{"126.0.0.0/7"},
		{"0.0.0.0/0"},
		{"169.254.169.254"},
		{"::1"},
		{"fe80::/10"},
		{"::/0"},
		{"::ffff:127.0.0.1/128"},
		{"::ffff:169.254.1.1/128"},
	} {
		assert.Error(t, ValidateConfigTrustedMediaCIDRs(invalid), "expected error for %v", invalid)
	}
}
