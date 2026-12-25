//go:build !darwin && !headless

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func applyComputerBarGlass(*application.WebviewWindow, float64) bool {
	return true
}

func blurComputerBar(*application.WebviewWindow) bool {
	return false
}
