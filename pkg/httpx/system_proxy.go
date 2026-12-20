package httpx

import (
	"net"
	"os"
	"strconv"
	"strings"
)

// SystemProxy is what the OS's system-wide proxy preferences point at.
// Empty fields mean the system has that protocol switched off.
type SystemProxy struct {
	HTTP    string   // URL for http:// requests (never set unless enabled)
	HTTPS   string   // URL for https:// requests (never set unless enabled)
	NoProxy []string // hosts that bypass the proxy
}

// empty reports whether the system has no usable proxy configured.
func (p SystemProxy) empty() bool { return p.HTTP == "" && p.HTTPS == "" }

// ApplySystemProxy copies the OS proxy settings into the HTTP_PROXY /
// HTTPS_PROXY / NO_PROXY environment variables, which is what Go's
// http.ProxyFromEnvironment reads. It is safe to call more than once and
// never overwrites a variable the user already exported: an explicit env var
// is a more specific statement than the system preference.
//
// ignore is the config's ignore_system_proxy switch. A subsystem that has a
// proxy of its own (provider JSON, web_search/web_fetch, an MCP server's
// `proxy`) builds its transport from that URL via NewTransport and therefore
// never consults the environment — its own proxy always wins over this.
func ApplySystemProxy(ignore bool) {
	if ignore {
		return
	}
	applySystemProxyEnv(detectSystemProxy())
}

func applySystemProxyEnv(sp SystemProxy) {
	if sp.empty() {
		return
	}
	setIfUnset("HTTP_PROXY", sp.HTTP)
	setIfUnset("HTTPS_PROXY", sp.HTTPS)
	if len(sp.NoProxy) > 0 {
		setIfUnset("NO_PROXY", strings.Join(sp.NoProxy, ","))
	}
}

// setIfUnset sets key only when neither it nor its lowercase spelling exists.
func setIfUnset(key, val string) {
	if val == "" {
		return
	}
	if os.Getenv(key) != "" || os.Getenv(strings.ToLower(key)) != "" {
		return
	}
	_ = os.Setenv(key, val)
}

// ParseScutilProxy parses the output of macOS `scutil --proxy` into proxy
// URLs. It is a plain function so the parsing rules can be tested on any OS.
func ParseScutilProxy(out string) SystemProxy {
	vals := make(map[string]string)
	var exceptions []string
	inExceptions := false
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if inExceptions {
			if line == "}" {
				inExceptions = false
				continue
			}
			if _, v, ok := strings.Cut(line, ":"); ok {
				if v = strings.TrimSpace(v); v != "" {
					exceptions = append(exceptions, v)
				}
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "ExceptionsList" && strings.HasPrefix(v, "<array>") {
			inExceptions = true
			continue
		}
		vals[k] = v
	}

	var sp SystemProxy
	proxyURL := func(enableKey, hostKey, portKey string) string {
		if vals[enableKey] != "1" {
			return ""
		}
		host := vals[hostKey]
		port, _ := strconv.Atoi(vals[portKey])
		if host == "" || port <= 0 {
			return ""
		}
		return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	}
	sp.HTTP = proxyURL("HTTPEnable", "HTTPProxy", "HTTPPort")
	sp.HTTPS = proxyURL("HTTPSEnable", "HTTPSProxy", "HTTPSPort")
	if sp.empty() && vals["SOCKSEnable"] == "1" {
		host := vals["SOCKSProxy"]
		port, _ := strconv.Atoi(vals["SOCKSPort"])
		if host != "" && port > 0 {
			u := "socks5://" + net.JoinHostPort(host, strconv.Itoa(port))
			sp.HTTP, sp.HTTPS = u, u
		}
	}
	sp.NoProxy = exceptions
	return sp
}
