//go:build darwin && !headless

package main

// openPermissionSettings 走启动器打开系统设置面板的同一条路（x-apple.systempreferences:
// 深链，不带本进程的环境变量）。隐私与安全性页没有别的打开办法。
func openPermissionSettings(url string) error { return openPane(url) }
