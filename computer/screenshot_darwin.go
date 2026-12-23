//go:build darwin

package computer

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// screencapturePath 是系统自带的截图工具：按窗口号（-l）只截那一个窗口，-o 不带阴影，
// -x 不出声。用它而不是 ScreenCaptureKit 是因为一条就够：SCK 要一套异步流与权限回调，
// 而这里要的只是一张图和它是哪个窗口。
const screencapturePath = "/usr/sbin/screencapture"

// Screenshot returns a PNG of one window — that window only, no shadow, no sound.
//
// 图片的像素尺寸是窗口的点尺寸乘屏幕缩放：Retina 屏上是 2 倍，调用方要按
// pixels/points 的比例换算点击坐标，不能假设一一对应。
func Screenshot(windowID uint32) ([]byte, error) {
	if windowID == 0 {
		return nil, errors.New("computer: window id required")
	}
	f, err := os.CreateTemp("", "tachi-window-*.png")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	f.Close()
	defer os.Remove(path)

	out, err := exec.Command(screencapturePath,
		"-l", strconv.FormatUint(uint64(windowID), 10), "-o", "-x", path).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("computer: screencapture: %v: %s", err, strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("computer: screencapture wrote no image (screen recording permission?)")
	}
	return data, nil
}
