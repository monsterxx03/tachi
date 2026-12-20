package httpx

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

const scutilClashSample = `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  FTPPassive : 1
  HTTPEnable : 1
  HTTPPort : 7890
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7890
  HTTPSProxy : 127.0.0.1
  ProxyAutoConfigEnable : 0
  SOCKSEnable : 0
}
`

func TestParseScutilProxy_HTTPAndHTTPS(t *testing.T) {
	sp := ParseScutilProxy(scutilClashSample)
	require.Equal(t, "http://127.0.0.1:7890", sp.HTTP)
	require.Equal(t, "http://127.0.0.1:7890", sp.HTTPS)
	require.Equal(t, []string{"*.local", "169.254/16"}, sp.NoProxy)
}

func TestParseScutilProxy_SOCKSOnly(t *testing.T) {
	sp := ParseScutilProxy(`<dictionary> {
  HTTPEnable : 0
  HTTPSEnable : 0
  SOCKSEnable : 1
  SOCKSPort : 7891
  SOCKSProxy : 127.0.0.1
}`)
	require.Equal(t, "socks5://127.0.0.1:7891", sp.HTTP)
	require.Equal(t, "socks5://127.0.0.1:7891", sp.HTTPS)
}

func TestParseScutilProxy_NothingEnabled(t *testing.T) {
	require.True(t, ParseScutilProxy(`<dictionary> {
  HTTPEnable : 0
  HTTPSEnable : 0
  SOCKSEnable : 0
}`).empty())
}

func TestApplySystemProxyEnv(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "")
	applySystemProxyEnv(SystemProxy{
		HTTP:    "http://127.0.0.1:7890",
		HTTPS:   "http://127.0.0.1:7890",
		NoProxy: []string{"*.local"},
	})
	require.Equal(t, "http://127.0.0.1:7890", os.Getenv("HTTP_PROXY"))
	require.Equal(t, "http://127.0.0.1:7890", os.Getenv("HTTPS_PROXY"))
	require.Equal(t, "*.local", os.Getenv("NO_PROXY"))
}

// An explicit env var is the user's own statement and must not be replaced.
func TestApplySystemProxyEnv_KeepsExportedVariables(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://10.0.0.1:3128")
	t.Setenv("HTTPS_PROXY", "")
	setIfUnset("HTTP_PROXY", "http://127.0.0.1:7890")
	require.Equal(t, "http://10.0.0.1:3128", os.Getenv("HTTP_PROXY"))
	setIfUnset("HTTPS_PROXY", "http://127.0.0.1:7890")
	require.Equal(t, "http://127.0.0.1:7890", os.Getenv("HTTPS_PROXY"))
}
