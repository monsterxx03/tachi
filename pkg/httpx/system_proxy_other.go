//go:build !darwin

package httpx

// detectSystemProxy is a no-op outside macOS: on the other platforms the
// process environment is the system proxy (HTTP_PROXY & co. are already
// honoured by http.ProxyFromEnvironment).
func detectSystemProxy() SystemProxy { return SystemProxy{} }
