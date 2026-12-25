//go:build darwin && !headless

package main

/*
#cgo CFLAGS: -mmacosx-version-min=12.0 -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

@interface NSWindow (TachiComputerBarGlass)
@property (readonly) WKWebView *webView;
@end

static WKWebView *tachiBarFindWebView(NSView *view)
{
    if ([view isKindOfClass:[WKWebView class]])
        return (WKWebView *)view;
    for (NSView *subview in [view subviews]) {
        WKWebView *found = tachiBarFindWebView(subview);
        if (found)
            return found;
    }
    return nil;
}

static BOOL tachiBarHasGlassView(NSView *view, Class glassClass)
{
    for (NSView *subview in [view subviews]) {
        if ((glassClass && [subview isKindOfClass:glassClass]) ||
            [subview isKindOfClass:[NSVisualEffectView class]]) {
            return YES;
        }
    }
    return NO;
}

// tachiApplyComputerBarGlass turns the floating computer-mode bar into a true
// translucent macOS glass panel: NSGlassEffectView (Liquid Glass) on macOS 26+,
// falling back to behind-window NSVisualEffectView on macOS 12-15, with the
// WKWebView background cleared so the live desktop blur shines through.
// Returns 1 on success, 0 if the native window/webview is not ready yet.
static int tachiApplyComputerBarGlass(void *nativeWindow, double cornerRadius)
{
    NSWindow *window = (NSWindow *)nativeWindow;
    if (!window)
        return 0;

    NSView *contentView = [window contentView];
    if (!contentView)
        return 0;

    WKWebView *webView = nil;
    if ([window respondsToSelector:@selector(webView)])
        webView = window.webView;
    if (!webView)
        webView = tachiBarFindWebView(contentView);
    if (!webView)
        return 0;

    [window setOpaque:NO];
    [window setBackgroundColor:[NSColor clearColor]];
    [window setHasShadow:YES];

    @try {
        [webView setValue:@NO forKey:@"drawsBackground"];
    } @catch (NSException *exception) {
        (void)exception;
    }
    if (@available(macOS 12.0, *)) {
        webView.underPageBackgroundColor = [NSColor clearColor];
    }

    Class glassClass = nil;
    if (@available(macOS 26.0, *)) {
        glassClass = NSClassFromString(@"NSGlassEffectView");
    }
    if (tachiBarHasGlassView(contentView, glassClass))
        return 1;

    if (glassClass) {
        NSView *glassView = [[glassClass alloc] initWithFrame:contentView.bounds];
        [glassView setAutoresizingMask:NSViewWidthSizable | NSViewHeightSizable];
        if ([glassView respondsToSelector:@selector(setCornerRadius:)]) {
            [glassView setValue:@(cornerRadius) forKey:@"cornerRadius"];
        }
        if ([glassView respondsToSelector:@selector(setStyle:)]) {
            // 0 = regular Liquid Glass: adapts contrast cleanly over light/dark apps.
            [glassView setValue:@(0) forKey:@"style"];
        }
        if (contentView.wantsLayer && contentView.layer) {
            contentView.layer.masksToBounds = NO;
        }
        [webView removeFromSuperview];
        [webView setFrame:glassView.bounds];
        [webView setAutoresizingMask:NSViewWidthSizable | NSViewHeightSizable];
        if ([glassView respondsToSelector:@selector(setContentView:)]) {
            [glassView setValue:webView forKey:@"contentView"];
        } else {
            [glassView addSubview:webView];
        }
        [contentView addSubview:glassView positioned:NSWindowBelow relativeTo:nil];
        [glassView release];
        return 1;
    }

    NSVisualEffectView *effectView = [[NSVisualEffectView alloc] initWithFrame:contentView.bounds];
    [effectView setAutoresizingMask:NSViewWidthSizable | NSViewHeightSizable];
    [effectView setMaterial:NSVisualEffectMaterialPopover];
    [effectView setBlendingMode:NSVisualEffectBlendingModeBehindWindow];
    [effectView setState:NSVisualEffectStateActive];
    [effectView setWantsLayer:YES];
    effectView.layer.cornerRadius = cornerRadius;
    effectView.layer.masksToBounds = YES;
    [contentView addSubview:effectView positioned:NSWindowBelow relativeTo:nil];
    [effectView release];
    return 1;
}

// tachiBlurComputerBar resigns key-window focus from the non-activating floating
// bar panel while keeping it visible on screen. On macOS, a NonActivating NSPanel
// can remain the key window even while another app (e.g. Chrome) is frontmost;
// ordering it out and immediately back in without activating returns keyboard
// routing to the active app so synthetic keyboard events are not swallowed by the bar.
// Returns 1 if the panel was key and resigned, 0 otherwise.
static int tachiBlurComputerBar(void *nativeWindow)
{
    NSWindow *window = (NSWindow *)nativeWindow;
    if (!window || ![window isKeyWindow])
        return 0;

    [window makeFirstResponder:nil];
    BOOL wasVisible = [window isVisible];
    NSWindowAnimationBehavior savedAnim = window.animationBehavior;
    window.animationBehavior = NSWindowAnimationBehaviorNone;
    [window orderOut:nil];
    if (wasVisible) {
        [window orderFrontRegardless];
    }
    window.animationBehavior = savedAnim;
    return 1;
}
*/
import "C"

import "github.com/wailsapp/wails/v3/pkg/application"

func applyComputerBarGlass(window *application.WebviewWindow, cornerRadius float64) bool {
	if window == nil {
		return false
	}
	native := window.NativeWindow()
	if native == nil {
		return false
	}
	return application.InvokeSyncWithResult(func() bool {
		return C.tachiApplyComputerBarGlass(native, C.double(cornerRadius)) != 0
	})
}

func blurComputerBar(window *application.WebviewWindow) bool {
	if window == nil {
		return false
	}
	native := window.NativeWindow()
	if native == nil {
		return false
	}
	return application.InvokeSyncWithResult(func() bool {
		return C.tachiBlurComputerBar(native) != 0
	})
}
