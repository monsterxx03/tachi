//go:build darwin && cgo

package computer

/*
#cgo CFLAGS: -x objective-c -Wno-deprecated-declarations
#cgo LDFLAGS: -framework ScreenCaptureKit -framework CoreGraphics -framework ImageIO -framework Foundation

#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ImageIO/ImageIO.h>
#import <Foundation/Foundation.h>
#import <pthread.h>
#import <errno.h>
#import <time.h>
#import <stdlib.h>
#import <string.h>

// 一帧一帧地拍：SCScreenshotManager（macOS 14+）而不是 SCStream —— 同步调用，没有回调
// 生命周期要管。SCK 的 completionHandler 是异步的，这里把它等成同步；它由 ScreenCaptureKit
// 自己的队列投递，不依赖主线程 runloop。
//
// 等待不用 dispatch semaphore：手动引用计数下 block 对 dispatch 对象的引用关系不好拿准，
// 而 3s 超时后晚到的 signal 可能打在已经释放的信号量上（libdispatch：deallocated while
// in use）。改用 pthread 条件变量 + 显式两方引用计数（调用方一份、回调一份）：
//   - 超时的调用方只放掉自己那份；晚到的回调发现没人要了（abandoned），不 retain 结果，
//     放掉自己那份并按需销毁。
//   - 结果对象只在回调里写、调用方只在 done 之后读（同一把 mutex 下），没有 __block 变量
//     的读写竞争，也不会留没人释放的 retain。
//
// SCShareableContent 的抓取很重，filter 按 displayID 缓存；抓失败就清掉缓存，下次重建
// （显示器销毁后 displayID 会变）。

typedef struct {
    pthread_mutex_t mu;
    pthread_cond_t cv;
    int refs;       // 调用方一份 + 回调一份
    int done;       // 回调写完了结果
    int abandoned;  // 调用方不等了——回调不要留着结果
    void *obj;      // 结果对象（回调 retain 过的 CGImageRef / SCShareableContent*）
    void *err;      // 回调 retain 过的 NSError*（可以没有）
} tachi_reach;

static tachi_reach *reach_new(void) {
    tachi_reach *r = (tachi_reach *)calloc(1, sizeof(tachi_reach));
    if (!r) return NULL;
    if (pthread_mutex_init(&r->mu, NULL) != 0) {
        free(r);
        return NULL;
    }
    if (pthread_cond_init(&r->cv, NULL) != 0) {
        pthread_mutex_destroy(&r->mu);
        free(r);
        return NULL;
    }
    r->refs = 2;
    return r;
}

static void reach_release(tachi_reach *r) {
    if (!r) return;
    pthread_mutex_lock(&r->mu);
    int last = (--r->refs == 0);
    pthread_mutex_unlock(&r->mu);
    if (last) {
        pthread_cond_destroy(&r->cv);
        pthread_mutex_destroy(&r->mu);
        free(r);
    }
}

// reach_wait 等回调完成（最多 3 秒）。完成返回 1，并把结果对象的所有权交给调用方
// （*obj / *err 可能为 NULL，由调用方释放）；超时返回 0 —— 此时已置 abandoned，调用方
// 什么结果都别碰，晚到的回调会自己处理掉。
static int reach_wait(tachi_reach *r, void **obj, void **err) {
    if (obj) *obj = NULL;
    if (err) *err = NULL;
    pthread_mutex_lock(&r->mu);
    struct timespec deadline;
    clock_gettime(CLOCK_REALTIME, &deadline);
    deadline.tv_sec += 3;
    while (!r->done) {
        if (pthread_cond_timedwait(&r->cv, &r->mu, &deadline) == ETIMEDOUT) break;
    }
    int done = r->done;
    if (done) {
        if (obj) {
            *obj = r->obj;
            r->obj = NULL;
        }
        if (err) {
            *err = r->err;
            r->err = NULL;
        }
    } else {
        r->abandoned = 1;
    }
    pthread_mutex_unlock(&r->mu);
    reach_release(r);
    return done;
}

static SCContentFilter *g_capture_filter = NULL;
static uint32_t g_capture_display = 0;

static SCContentFilter *g_win_filter = NULL;
static uint32_t g_win_id = 0;

static void tachi_capture_reset_filter(void) {
    if (g_capture_filter) {
        [g_capture_filter release];
        g_capture_filter = NULL;
    }
    g_capture_display = 0;
}

static void tachi_win_capture_reset_filter(void) {
    if (g_win_filter) {
        [g_win_filter release];
        g_win_filter = NULL;
    }
    g_win_id = 0;
}

static int32_t tachi_display_capture_available(void) {
    if (@available(macOS 14.0, *)) {
        return NSClassFromString(@"SCScreenshotManager") != NULL
            && NSClassFromString(@"SCShareableContent") != NULL
            && NSClassFromString(@"SCContentFilter") != NULL;
    }
    return 0;
}

// tachi_capture_filter_for 取（必要时建）displayID 的 SCContentFilter；失败返回 NULL。
static SCContentFilter *tachi_capture_filter_for(uint32_t displayID) {
    if (@available(macOS 14.0, *)) {
        if (g_capture_filter && g_capture_display == displayID) return g_capture_filter;
        tachi_capture_reset_filter();
        tachi_reach *r = reach_new();
        if (!r) return NULL;
        [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                                     onScreenWindowsOnly:NO
                                                       completionHandler:^(SCShareableContent *content, NSError *error) {
            (void)error;
            pthread_mutex_lock(&r->mu);
            if (!r->abandoned) {
                r->obj = content ? (void *)[content retain] : NULL;
                r->done = 1;
                pthread_cond_broadcast(&r->cv);
            }
            pthread_mutex_unlock(&r->mu);
            reach_release(r);
        }];
        void *obj = NULL;
        if (!reach_wait(r, &obj, NULL)) return NULL;
        SCShareableContent *got = (SCShareableContent *)obj;
        if (!got) return NULL;
        SCDisplay *target = nil;
        for (SCDisplay *d in [got displays]) {
            if ([d displayID] == displayID) { target = d; break; }
        }
        if (target) {
            g_capture_filter = [[SCContentFilter alloc] initWithDisplay:target excludingWindows:@[]];
            g_capture_display = displayID;
        }
        [got release];
        return g_capture_filter;
    }
    return NULL;
}

// tachi_win_capture_filter_for 取（必要时建）单个 windowID 的独立 SCContentFilter；
// 抓单个窗口本身（不含菜单栏、浮条或其它窗口），即使窗口在虚拟屏上或被遮挡也能抓到。
static SCContentFilter *tachi_win_capture_filter_for(uint32_t windowID) {
    if (@available(macOS 14.0, *)) {
        if (g_win_filter && g_win_id == windowID) return g_win_filter;
        tachi_win_capture_reset_filter();
        tachi_reach *r = reach_new();
        if (!r) return NULL;
        [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                                     onScreenWindowsOnly:NO
                                                       completionHandler:^(SCShareableContent *content, NSError *error) {
            (void)error;
            pthread_mutex_lock(&r->mu);
            if (!r->abandoned) {
                r->obj = content ? (void *)[content retain] : NULL;
                r->done = 1;
                pthread_cond_broadcast(&r->cv);
            }
            pthread_mutex_unlock(&r->mu);
            reach_release(r);
        }];
        void *obj = NULL;
        if (!reach_wait(r, &obj, NULL)) return NULL;
        SCShareableContent *got = (SCShareableContent *)obj;
        if (!got) return NULL;
        SCWindow *target = nil;
        for (SCWindow *w in [got windows]) {
            if ([w windowID] == windowID) { target = w; break; }
        }
        if (target) {
            g_win_filter = [[SCContentFilter alloc] initWithDesktopIndependentWindow:target];
            g_win_id = windowID;
        }
        [got release];
        return g_win_filter;
    }
    return NULL;
}

// tachi_capture_window_luma 把单个窗口缩到 width×height 的 8 位灰度格写入 outBuf（长度需 >= width*height）。
// 不编码 PNG/JPEG、不写临时文件，只用来做像素变化对比。成功返回 1，失败返回 0。
static int32_t tachi_capture_window_luma(uint32_t windowID, int width, int height,
                                         unsigned char *outBuf, char *errbuf, size_t errlen) {
    if (errbuf && errlen) errbuf[0] = 0;
    if (!outBuf || width <= 0 || height <= 0) {
        if (errbuf) snprintf(errbuf, errlen, "invalid luma buffer");
        return 0;
    }
    if (!tachi_display_capture_available()) {
        if (errbuf) snprintf(errbuf, errlen, "window visual capture needs macOS 14 or newer");
        return 0;
    }
    if (@available(macOS 14.0, *)) {
        NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
        SCContentFilter *filter = tachi_win_capture_filter_for(windowID);
        if (!filter) {
            if (errbuf) snprintf(errbuf, errlen, "window %u not found for capture", windowID);
            [pool drain];
            return 0;
        }
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width = (size_t)width;
        cfg.height = (size_t)height;
        cfg.showsCursor = NO;
        cfg.scalesToFit = YES;
        if ([cfg respondsToSelector:@selector(setIgnoreShadowsSingleWindow:)]) {
            cfg.ignoreShadowsSingleWindow = YES;
        }

        tachi_reach *r = reach_new();
        if (!r) {
            [cfg release];
            [pool drain];
            return 0;
        }
        [SCScreenshotManager captureImageWithFilter:filter
                                      configuration:cfg
                                  completionHandler:^(CGImageRef img, NSError *error) {
            pthread_mutex_lock(&r->mu);
            if (!r->abandoned) {
                if (img) r->obj = (void *)CGImageRetain(img);
                if (error) r->err = (void *)[error retain];
                r->done = 1;
                pthread_cond_broadcast(&r->cv);
            }
            pthread_mutex_unlock(&r->mu);
            reach_release(r);
        }];
        void *obj = NULL;
        void *errObj = NULL;
        int done = reach_wait(r, &obj, &errObj);
        [cfg release];
        CGImageRef image = (CGImageRef)obj;
        NSError *capErr = (NSError *)errObj;
        if (!done || !image) {
            if (capErr) {
                if (errbuf) snprintf(errbuf, errlen, "%s", [[capErr localizedDescription] UTF8String]);
                [capErr release];
            } else if (!done) {
                if (errbuf) snprintf(errbuf, errlen, "window capture timed out");
            } else if (errbuf) {
                snprintf(errbuf, errlen, "window capture returned no image");
            }
            if (image) CGImageRelease(image);
            tachi_win_capture_reset_filter();
            [pool drain];
            return 0;
        }
        if (capErr) [capErr release];

        CGColorSpaceRef cs = CGColorSpaceCreateDeviceGray();
        CGContextRef ctx = cs ? CGBitmapContextCreate(outBuf, (size_t)width, (size_t)height,
                                                      8, (size_t)width, cs, (CGBitmapInfo)kCGImageAlphaNone) : NULL;
        if (cs) CGColorSpaceRelease(cs);
        if (!ctx) {
            CGImageRelease(image);
            if (errbuf) snprintf(errbuf, errlen, "could not create grayscale context");
            [pool drain];
            return 0;
        }
        CGContextSetInterpolationQuality(ctx, kCGInterpolationLow);
        CGContextDrawImage(ctx, CGRectMake(0, 0, (CGFloat)width, (CGFloat)height), image);
        CGContextRelease(ctx);
        CGImageRelease(image);
        [pool drain];
        return 1;
    }
    return 0;
}

// tachi_encode_cgimage_jpeg 把 CGImage 编码为 JPEG（quality 1-100），返回 malloc 的字节。
static void *tachi_encode_cgimage_jpeg(CGImageRef image, int quality, size_t *outLen, char *errbuf, size_t errlen) {
    if (outLen) *outLen = 0;
    CFMutableDataRef data = CFDataCreateMutable(NULL, 0);
    CGImageDestinationRef dest = data ? CGImageDestinationCreateWithData(data, CFSTR("public.jpeg"), 1, NULL) : NULL;
    if (!data || !dest) {
        if (dest) CFRelease(dest);
        if (data) CFRelease(data);
        if (errbuf) snprintf(errbuf, errlen, "could not start JPEG encoding");
        return NULL;
    }
    double q = (double)quality / 100.0;
    CFNumberRef qnum = CFNumberCreate(NULL, kCFNumberDoubleType, &q);
    if (!qnum) {
        CFRelease(dest);
        CFRelease(data);
        if (errbuf) snprintf(errbuf, errlen, "out of memory");
        return NULL;
    }
    const void *keys[1] = { kCGImageDestinationLossyCompressionQuality };
    const void *vals[1] = { qnum };
    CFDictionaryRef opts = CFDictionaryCreate(NULL, keys, vals, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    CFRelease(qnum);
    CGImageDestinationAddImage(dest, image, opts);
    if (opts) CFRelease(opts);
    BOOL ok = CGImageDestinationFinalize(dest);
    CFRelease(dest);
    if (!ok) {
        CFRelease(data);
        if (errbuf) snprintf(errbuf, errlen, "JPEG encoding failed");
        return NULL;
    }
    CFIndex n = CFDataGetLength(data);
    void *buf = malloc((size_t)n);
    if (!buf) {
        CFRelease(data);
        if (errbuf) snprintf(errbuf, errlen, "out of memory");
        return NULL;
    }
    memcpy(buf, CFDataGetBytePtr(data), (size_t)n);
    if (outLen) *outLen = (size_t)n;
    CFRelease(data);
    return buf;
}

// tachi_capture_window_jpeg 用 ScreenCaptureKit 在内存里直接抓取单个窗口、硬件缩放到 width×height
// 并编码为 JPEG（无阴影、不写临时文件、不起外部进程）。成功返回 malloc 字节，调用方 free。
static void *tachi_capture_window_jpeg(uint32_t windowID, int width, int height, int quality,
                                       size_t *outLen, char *errbuf, size_t errlen) {
    if (outLen) *outLen = 0;
    if (errbuf && errlen) errbuf[0] = 0;
    if (width <= 0 || height <= 0) {
        if (errbuf) snprintf(errbuf, errlen, "invalid screenshot dimensions");
        return NULL;
    }
    if (!tachi_display_capture_available()) {
        if (errbuf) snprintf(errbuf, errlen, "window screenshot capture needs macOS 14 or newer");
        return NULL;
    }
    if (@available(macOS 14.0, *)) {
        NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
        SCContentFilter *filter = tachi_win_capture_filter_for(windowID);
        if (!filter) {
            if (errbuf) snprintf(errbuf, errlen, "window %u not found for capture", windowID);
            [pool drain];
            return NULL;
        }
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width = (size_t)width;
        cfg.height = (size_t)height;
        cfg.showsCursor = NO;
        cfg.scalesToFit = YES;
        if ([cfg respondsToSelector:@selector(setIgnoreShadowsSingleWindow:)]) {
            cfg.ignoreShadowsSingleWindow = YES;
        }

        tachi_reach *r = reach_new();
        if (!r) {
            [cfg release];
            [pool drain];
            return NULL;
        }
        [SCScreenshotManager captureImageWithFilter:filter
                                      configuration:cfg
                                  completionHandler:^(CGImageRef img, NSError *error) {
            pthread_mutex_lock(&r->mu);
            if (!r->abandoned) {
                if (img) r->obj = (void *)CGImageRetain(img);
                if (error) r->err = (void *)[error retain];
                r->done = 1;
                pthread_cond_broadcast(&r->cv);
            }
            pthread_mutex_unlock(&r->mu);
            reach_release(r);
        }];
        void *obj = NULL;
        void *errObj = NULL;
        int done = reach_wait(r, &obj, &errObj);
        [cfg release];
        CGImageRef image = (CGImageRef)obj;
        NSError *capErr = (NSError *)errObj;
        if (!done || !image) {
            if (capErr) {
                if (errbuf) snprintf(errbuf, errlen, "%s", [[capErr localizedDescription] UTF8String]);
                [capErr release];
            } else if (!done) {
                if (errbuf) snprintf(errbuf, errlen, "window capture timed out");
            } else if (errbuf) {
                snprintf(errbuf, errlen, "window capture returned no image");
            }
            if (image) CGImageRelease(image);
            tachi_win_capture_reset_filter();
            [pool drain];
            return NULL;
        }
        if (capErr) [capErr release];

        void *buf = tachi_encode_cgimage_jpeg(image, quality, outLen, errbuf, errlen);
        CGImageRelease(image);
        [pool drain];
        return buf;
    }
    return NULL;
}

// tachi_capture_display_jpeg 拍一帧 displayID 的 JPEG（width×height，quality 1-100）。
// 成功返回 malloc 的字节（*outLen 长度，调用方 free）；失败返回 NULL，原因写进 errbuf。
static void *tachi_capture_display_jpeg(uint32_t displayID, int width, int height, int quality,
                                        size_t *outLen, char *errbuf, size_t errlen) {
    if (outLen) *outLen = 0;
    if (errbuf && errlen) errbuf[0] = 0;
    if (!tachi_display_capture_available()) {
        if (errbuf) snprintf(errbuf, errlen, "screen capture of a display needs macOS 14 or newer");
        return NULL;
    }
    if (@available(macOS 14.0, *)) {
        NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
        SCContentFilter *filter = tachi_capture_filter_for(displayID);
        if (!filter) {
            if (errbuf) snprintf(errbuf, errlen, "no screen capture filter for display %u", displayID);
            [pool drain];
            return NULL;
        }
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width = (size_t)width;
        cfg.height = (size_t)height;
        cfg.showsCursor = NO;

        tachi_reach *r = reach_new();
        if (!r) {
            [cfg release];
            [pool drain];
            return NULL;
        }
        [SCScreenshotManager captureImageWithFilter:filter
                                      configuration:cfg
                                  completionHandler:^(CGImageRef img, NSError *error) {
            pthread_mutex_lock(&r->mu);
            if (!r->abandoned) {
                if (img) r->obj = (void *)CGImageRetain(img);
                if (error) r->err = (void *)[error retain];
                r->done = 1;
                pthread_cond_broadcast(&r->cv);
            }
            pthread_mutex_unlock(&r->mu);
            reach_release(r);
        }];
        void *obj = NULL;
        void *errObj = NULL;
        int done = reach_wait(r, &obj, &errObj);
        [cfg release];
        CGImageRef image = (CGImageRef)obj;
        NSError *capErr = (NSError *)errObj;
        if (!done || !image) {
            if (capErr) {
                if (errbuf) snprintf(errbuf, errlen, "%s", [[capErr localizedDescription] UTF8String]);
                [capErr release];
            } else if (!done) {
                if (errbuf) snprintf(errbuf, errlen, "screen capture timed out");
            } else if (errbuf) {
                snprintf(errbuf, errlen, "screen capture returned no image (is screen recording allowed?)");
            }
            if (image) CGImageRelease(image);
            tachi_capture_reset_filter();
            [pool drain];
            return NULL;
        }
        if (capErr) [capErr release];

        void *buf = tachi_encode_cgimage_jpeg(image, quality, outLen, errbuf, errlen);
        CGImageRelease(image);
        [pool drain];
        return buf;
    }
    return NULL;
}
*/
import "C"

import (
	"errors"
	"sync"
)

// captureMu 串行化显示器的 SCK 调用，winCaptureMu 串行化单窗口的 SCK 抓图与像素网格探测：
// 两边各自缓存 filter，互不阻塞（右侧「电脑画面」直播时不会卡住动作后的截图或刷新等待）。
var (
	captureMu    sync.Mutex
	winCaptureMu sync.Mutex
)

func nativeDisplayCaptureAvailable() bool {
	return C.tachi_display_capture_available() != 0
}

func nativeCaptureWindowLuma(windowID uint32, width, height int) ([]byte, error) {
	winCaptureMu.Lock()
	defer winCaptureMu.Unlock()
	buf := make([]byte, width*height)
	var errbuf [256]C.char
	ok := C.tachi_capture_window_luma(
		C.uint32_t(windowID), C.int(width), C.int(height),
		(*C.uchar)(&buf[0]), &errbuf[0], C.size_t(len(errbuf)),
	)
	if ok == 0 {
		msg := C.GoString(&errbuf[0])
		if msg == "" {
			msg = "window visual capture failed"
		}
		return nil, errors.New(msg)
	}
	return buf, nil
}

func nativeCaptureWindowJPEG(windowID uint32, width, height, quality int) ([]byte, error) {
	winCaptureMu.Lock()
	defer winCaptureMu.Unlock()
	var outLen C.size_t
	var errbuf [256]C.char
	p := C.tachi_capture_window_jpeg(C.uint32_t(windowID), C.int(width), C.int(height), C.int(quality),
		&outLen, &errbuf[0], C.size_t(len(errbuf)))
	if p == nil {
		msg := C.GoString(&errbuf[0])
		if msg == "" {
			msg = "window screenshot capture failed"
		}
		return nil, errors.New(msg)
	}
	defer C.free(p)
	return C.GoBytes(p, C.int(outLen)), nil
}

func nativeCaptureDisplayJPEG(displayID uint32, width, height, quality int) ([]byte, error) {
	captureMu.Lock()
	defer captureMu.Unlock()
	var outLen C.size_t
	var errbuf [256]C.char
	p := C.tachi_capture_display_jpeg(C.uint32_t(displayID), C.int(width), C.int(height), C.int(quality),
		&outLen, &errbuf[0], C.size_t(len(errbuf)))
	if p == nil {
		msg := C.GoString(&errbuf[0])
		if msg == "" {
			msg = "screen capture failed"
		}
		return nil, errors.New(msg)
	}
	defer C.free(p)
	return C.GoBytes(p, C.int(outLen)), nil
}
