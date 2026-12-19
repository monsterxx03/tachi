//go:build darwin

package termvt

// defaultUTF8Locale is used when the inherited environment carries no locale
// (GUI apps launched from Finder/Dock have none) or a non-UTF-8 one. Without a
// UTF-8 locale, zsh counts prompt characters as bytes and misplaces its cursor
// on prompts that contain non-ASCII glyphs (➜, ✭).
const defaultUTF8Locale = "en_US.UTF-8"
