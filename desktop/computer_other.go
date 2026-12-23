//go:build !darwin || headless

package main

import "errors"

func openPermissionSettings(string) error {
	return errors.New("电脑操作只在 macOS 桌面端可用")
}
