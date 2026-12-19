//go:build darwin && !headless

package main

/*
#cgo CFLAGS: -mmacosx-version-min=10.13 -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework Carbon

#import <Cocoa/Cocoa.h>
#import <Carbon/Carbon.h>
#import <dispatch/dispatch.h>
#import <stdint.h>

static CFStringRef tachiLastChineseSourceID = NULL;

static CFStringRef tachiSourceID(TISInputSourceRef src)
{
    if (!src)
        return NULL;
    return (CFStringRef)TISGetInputSourceProperty(src, kTISPropertyInputSourceID);
}

static Boolean tachiSourceIsKeyboard(TISInputSourceRef src)
{
    if (!src)
        return false;
    CFStringRef cat = (CFStringRef)TISGetInputSourceProperty(src, kTISPropertyInputSourceCategory);
    if (!cat || !CFEqual(cat, kTISCategoryKeyboardInputSource))
        return false;
    CFBooleanRef selectable = (CFBooleanRef)TISGetInputSourceProperty(src, kTISPropertyInputSourceIsSelectCapable);
    return selectable && CFBooleanGetValue(selectable);
}

static Boolean tachiSourceIsASCIIKeyboardLayout(TISInputSourceRef src)
{
    if (!tachiSourceIsKeyboard(src))
        return false;
    CFStringRef typ = (CFStringRef)TISGetInputSourceProperty(src, kTISPropertyInputSourceType);
    if (!typ || !CFEqual(typ, kTISTypeKeyboardLayout))
        return false;
    CFBooleanRef ascii = (CFBooleanRef)TISGetInputSourceProperty(src, kTISPropertyInputSourceIsASCIICapable);
    return ascii && CFBooleanGetValue(ascii);
}

static Boolean tachiContainsCI(CFStringRef haystack, CFStringRef needle)
{
    if (!haystack || !needle)
        return false;
    CFRange r = CFStringFind(haystack, needle, kCFCompareCaseInsensitive);
    return r.location != kCFNotFound;
}

static Boolean tachiSourceIsChinese(TISInputSourceRef src)
{
    if (!tachiSourceIsKeyboard(src))
        return false;
    if (tachiSourceIsASCIIKeyboardLayout(src))
        return false;

    CFArrayRef langs = (CFArrayRef)TISGetInputSourceProperty(src, kTISPropertyInputSourceLanguages);
    if (langs) {
        CFIndex count = CFArrayGetCount(langs);
        for (CFIndex i = 0; i < count; i++) {
            CFStringRef lang = (CFStringRef)CFArrayGetValueAtIndex(langs, i);
            if (lang && CFStringHasPrefix(lang, CFSTR("zh")))
                return true;
        }
    }

    CFStringRef sid = tachiSourceID(src);
    if (sid) {
        if (tachiContainsCI(sid, CFSTR("pinyin")) ||
            tachiContainsCI(sid, CFSTR("wubi")) ||
            tachiContainsCI(sid, CFSTR("shuangpin")) ||
            tachiContainsCI(sid, CFSTR("scim")) ||
            tachiContainsCI(sid, CFSTR("tcim")) ||
            tachiContainsCI(sid, CFSTR("sogou")) ||
            tachiContainsCI(sid, CFSTR("wetype")) ||
            tachiContainsCI(sid, CFSTR("rime")) ||
            tachiContainsCI(sid, CFSTR("chinese"))) {
            return true;
        }
    }
    return false;
}

static void tachiRememberChineseID(CFStringRef sid)
{
    if (!sid)
        return;
    if (tachiLastChineseSourceID) {
        if (CFEqual(tachiLastChineseSourceID, sid))
            return;
        CFRelease(tachiLastChineseSourceID);
    }
    tachiLastChineseSourceID = (CFStringRef)CFRetain(sid);
}

static void tachiSelectInputMethodWork(void *ctx)
{
    int mode = (int)(intptr_t)ctx;
    if (!NSApp || ![NSApp isActive])
        return;

    TISInputSourceRef cur = TISCopyCurrentKeyboardInputSource();
    if (cur) {
        if (tachiSourceIsChinese(cur))
            tachiRememberChineseID(tachiSourceID(cur));
        if (mode == 1 && tachiSourceIsASCIIKeyboardLayout(cur)) {
            CFRelease(cur);
            return;
        }
        if (mode == 2 && tachiSourceIsChinese(cur)) {
            CFRelease(cur);
            return;
        }
        CFRelease(cur);
    }

    if (mode == 1) {
        TISInputSourceRef ascii = TISCopyCurrentASCIICapableKeyboardLayoutInputSource();
        if (ascii) {
            TISSelectInputSource(ascii);
            CFRelease(ascii);
            return;
        }
        CFArrayRef list = TISCreateInputSourceList(NULL, false);
        if (!list)
            return;
        CFIndex n = CFArrayGetCount(list);
        for (CFIndex i = 0; i < n; i++) {
            TISInputSourceRef src = (TISInputSourceRef)CFArrayGetValueAtIndex(list, i);
            if (tachiSourceIsASCIIKeyboardLayout(src)) {
                TISSelectInputSource(src);
                break;
            }
        }
        CFRelease(list);
        return;
    }

    if (mode == 2) {
        CFArrayRef list = TISCreateInputSourceList(NULL, false);
        if (!list)
            return;
        CFIndex n = CFArrayGetCount(list);
        TISInputSourceRef preferred = NULL;
        TISInputSourceRef fallback = NULL;
        for (CFIndex i = 0; i < n; i++) {
            TISInputSourceRef src = (TISInputSourceRef)CFArrayGetValueAtIndex(list, i);
            if (!tachiSourceIsChinese(src))
                continue;
            CFStringRef sid = tachiSourceID(src);
            if (tachiLastChineseSourceID && sid && CFEqual(sid, tachiLastChineseSourceID)) {
                preferred = src;
                break;
            }
            if (!fallback)
                fallback = src;
        }
        TISInputSourceRef target = preferred ? preferred : fallback;
        if (target) {
            tachiRememberChineseID(tachiSourceID(target));
            TISSelectInputSource(target);
        }
        CFRelease(list);
    }
}

static void tachiSetInputMethodAsync(int mode)
{
    dispatch_async_f(dispatch_get_main_queue(), (void *)(intptr_t)mode, tachiSelectInputMethodWork);
}
*/
import "C"

const (
	imeModeEnglish = 1
	imeModeChinese = 2
)

// platformSetInputMethod switches the active macOS keyboard input source on the
// main thread when the Tachi window is frontmost. Demo runs never touch system IME.
func platformSetInputMethod(mode string) {
	if demoEnabled() {
		return
	}
	switch mode {
	case "en":
		C.tachiSetInputMethodAsync(C.int(imeModeEnglish))
	case "zh":
		C.tachiSetInputMethodAsync(C.int(imeModeChinese))
	}
}
