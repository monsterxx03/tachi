//go:build linux

package termvt

// defaultUTF8Locale is used when the inherited environment carries no locale
// or a non-UTF-8 one. C.UTF-8 ships with glibc itself, so it exists on hosts
// that never generated en_US.UTF-8 (minimal containers, servers).
const defaultUTF8Locale = "C.UTF-8"
