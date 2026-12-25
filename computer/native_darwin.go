//go:build darwin && cgo

package computer

/*
#cgo CFLAGS: -x objective-c -Wno-deprecated-declarations
#cgo LDFLAGS: -framework ApplicationServices -framework CoreGraphics -framework AppKit -framework Carbon

#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#import <AppKit/AppKit.h>
#import <dispatch/dispatch.h>
#include <dlfcn.h>
#include <math.h>
#include <pthread.h>
#import <stdbool.h>
#import <stdio.h>
#import <stdlib.h>
#import <string.h>

// ── 一个很小的 JSON 字符串构建器 ─────────────────────────────────────────────
// 整个 C 侧把结果写成 JSON 字符串再交回 Go：结构体数组要以二进制穿过 cgo 反而是
// 更多的手工活，而这里的数据是给人看的（不是热路径）。

typedef struct {
    char  *p;
    size_t len;
    size_t cap;
    int    failed; // 一旦内存分配失败就钉住：之后所有写入都是空操作，末尾由 sb_finish 报失败
} tachi_sb;

static void sb_init(tachi_sb *b) {
    b->cap = 512;
    b->len = 0;
    b->failed = 0;
    b->p = (char *)malloc(b->cap);
    if (b->p) b->p[0] = 0;
    else b->failed = 1;
}

// sb_grow 在 realloc 失败时把 failed 钉住——绝不能留着一个「旧指针 + 旧容量」让
// sb_addn 继续 memcpy 写越界（realloc 失败时旧缓冲还在，但容量不够这次要写的东西）。
static void sb_grow(tachi_sb *b, size_t need) {
    if (!b->p || b->failed) return;
    if (b->len + need + 1 <= b->cap) return;
    size_t cap = b->cap;
    while (cap < b->len + need + 1) cap *= 2;
    char *np = (char *)realloc(b->p, cap);
    if (!np) {
        b->failed = 1;
        return;
    }
    b->p = np;
    b->cap = cap;
}

static void sb_addn(tachi_sb *b, const char *s, size_t n) {
    if (!b->p || b->failed) return;
    sb_grow(b, n);
    if (!b->p || b->failed) return;
    memcpy(b->p + b->len, s, n);
    b->len += n;
    b->p[b->len] = 0;
}

// sb_finish hands back the buffer, or NULL when a write failed part way (so Go sees a
// failed build instead of a truncated JSON document).
static char *sb_finish(tachi_sb *b) {
    if (b->failed) {
        free(b->p);
        b->p = NULL;
        return NULL;
    }
    return b->p;
}

static void sb_adds(tachi_sb *b, const char *s) { sb_addn(b, s, strlen(s)); }
static void sb_addc(tachi_sb *b, char c) { sb_addn(b, &c, 1); }

static void sb_addf(tachi_sb *b, double v) {
    char buf[48];
    snprintf(buf, sizeof buf, "%.2f", v);
    sb_adds(b, buf);
}

static void sb_addi(tachi_sb *b, long long v) {
    char buf[32];
    snprintf(buf, sizeof buf, "%lld", v);
    sb_adds(b, buf);
}

// 文本属性的字节上限：一个长文档的 value 可以是几 MB，那会把一次读树变成一次整页拷贝。
#define TACHI_MAX_TEXT 200

// 截到不超过 max 字节，但停在 UTF-8 字符边界上。
static size_t utf8_cut(const char *s, size_t n, size_t max) {
    if (n <= max) return n;
    size_t cut = max;
    while (cut > 0 && ((unsigned char)s[cut] & 0xC0) == 0x80) cut--;
    return cut;
}

static void sb_add_quoted(tachi_sb *b, const char *s, size_t n) {
    sb_addc(b, '"');
    for (size_t i = 0; i < n; i++) {
        unsigned char c = (unsigned char)s[i];
        switch (c) {
        case '"':  sb_adds(b, "\\\""); break;
        case '\\': sb_adds(b, "\\\\"); break;
        case '\n': sb_adds(b, "\\n"); break;
        case '\r': sb_adds(b, "\\r"); break;
        case '\t': sb_adds(b, "\\t"); break;
        default:
            if (c < 0x20) {
                char buf[8];
                snprintf(buf, sizeof buf, "\\u%04x", c);
                sb_adds(b, buf);
            } else {
                sb_addc(b, (char)c);
            }
        }
    }
    sb_addc(b, '"');
}

// cfstr_utf8 把 CFString 转成新分配的 UTF-8 缓冲（调用方 free），长度经 outn 带回。
static char *cfstr_utf8(CFStringRef s, size_t *outn) {
    CFIndex len = CFStringGetLength(s);
    CFIndex max = CFStringGetMaximumSizeForEncoding(len, kCFStringEncodingUTF8) + 1;
    if (max <= 0) max = 1;
    char *buf = (char *)malloc((size_t)max);
    if (!buf) return NULL;
    CFIndex used = 0;
    CFStringGetBytes(s, CFRangeMake(0, len), kCFStringEncodingUTF8, 0, false,
                     (UInt8 *)buf, max - 1, &used);
    buf[used] = 0;
    if (outn) *outn = (size_t)used;
    return buf;
}

// sb_add_text 输出一个字符串属性；不是字符串（没这个属性、或值为数字/布尔）时写 null。
static void sb_add_text(tachi_sb *b, CFTypeRef v) {
    if (!v || CFGetTypeID(v) != CFStringGetTypeID()) {
        sb_adds(b, "null");
        return;
    }
    size_t n = 0;
    char *s = cfstr_utf8((CFStringRef)v, &n);
    if (!s) {
        sb_adds(b, "null");
        return;
    }
    sb_add_quoted(b, s, utf8_cut(s, n, TACHI_MAX_TEXT));
    free(s);
}

// ── 辅助功能树 ──────────────────────────────────────────────────────────────

static CFTypeRef ax_get(AXUIElementRef el, CFStringRef attr) {
    CFTypeRef v = NULL;
    if (AXUIElementCopyAttributeValue(el, attr, &v) != kAXErrorSuccess) return NULL;
    return v;
}

// ax_bounds 读一个元素的位置与大小。两者都有才算有——只写一半坐标的点不出来。
static bool ax_bounds(AXUIElementRef el, CGPoint *pt, CGSize *sz) {
    CFTypeRef pv = ax_get(el, kAXPositionAttribute);
    CFTypeRef sv = ax_get(el, kAXSizeAttribute);
    bool okp = pv && CFGetTypeID(pv) == AXValueGetTypeID() &&
        AXValueGetValue((AXValueRef)pv, kAXValueCGPointType, pt);
    bool oks = sv && CFGetTypeID(sv) == AXValueGetTypeID() &&
        AXValueGetValue((AXValueRef)sv, kAXValueCGSizeType, sz);
    if (pv) CFRelease(pv);
    if (sv) CFRelease(sv);
    return okp && oks;
}

static void sb_add_bounds(tachi_sb *b, AXUIElementRef el) {
    CGPoint pt = {0, 0};
    CGSize sz = {0, 0};
    if (!ax_bounds(el, &pt, &sz)) {
        sb_adds(b, "null");
        return;
    }
    sb_adds(b, "{\"x\":");
    sb_addf(b, pt.x);
    sb_adds(b, ",\"y\":");
    sb_addf(b, pt.y);
    sb_adds(b, ",\"width\":");
    sb_addf(b, sz.width);
    sb_adds(b, ",\"height\":");
    sb_addf(b, sz.height);
    sb_addc(b, '}');
}

// 编号：可操作元素（有 AXPress 的，或输入类控件）在遍历时拿一个 eN，同时把保留住的
// AXUIElementRef 按同一顺序放进 refs——Go 侧用这张表把 ref 解析回控件。
typedef struct {
    void **items;
    int    n;
    int    cap;
} tachi_refs;

static void refs_init(tachi_refs *r, int cap) {
    if (cap < 1) cap = 1;
    r->items = (void **)malloc(sizeof(void *) * (size_t)cap);
    r->n = 0;
    r->cap = r->items ? cap : 0;
}

// refs_add 记下一个保留住的可操作元素并返回它 1 起的编号（0 = 分配失败 = 这个元素没有编号）。
//
// 数组按需增长：节点预算是**每个窗口各一份**（每个窗口最多 maxNodes 个节点），编号句柄
// 不能整份应用共用一份固定容量——多窗口应用的前两个窗口就能把它用光，目标窗口（按
// 位置/标题选出的那个）一个 [eN] 都拿不到。
static int refs_add(tachi_refs *r, AXUIElementRef el) {
    if (!r) return 0;
    if (r->n >= r->cap) {
        int cap = r->cap < 16 ? 16 : r->cap * 2;
        void **np = (void **)realloc(r->items, sizeof(void *) * (size_t)cap);
        if (!np) return 0;
        r->items = np;
        r->cap = cap;
    }
    CFRetain(el);
    r->items[r->n] = (void *)el;
    r->n++;
    return r->n;
}

static void ax_dump(tachi_sb *b, AXUIElementRef el, int depth, int maxDepth,
                    int *count, int maxNodes, int *truncated, tachi_refs *refs) {
    if (*count >= maxNodes) {
        *truncated = 1;
        return;
    }
    (*count)++;

    // 消息超时不继承给子元素（AXUIElement.h: "Setting the timeout on another accessibility
    // object sets it only for that object"）——每个节点都要自己设，否则子元素的每次属性读取
    // 都用默认的 6 秒超时，一个半卡死的应用能把整次读树拖死（cgo 调用不可中断，连停止都停不住）。
    AXUIElementSetMessagingTimeout(el, 2.0);

    CFTypeRef roleV = ax_get(el, kAXRoleAttribute);
    CFArrayRef acts = NULL;
    if (AXUIElementCopyActionNames(el, &acts) != kAXErrorSuccess) acts = NULL;

    int refNo = 0;
    if (refs) {
        int press = 0;
        if (acts) {
            CFIndex an = CFArrayGetCount(acts);
            for (CFIndex i = 0; i < an; i++) {
                if (CFEqual(CFArrayGetValueAtIndex(acts, i), CFSTR("AXPress"))) { press = 1; break; }
            }
        }
        int inputRole = 0;
        if (roleV && CFGetTypeID(roleV) == CFStringGetTypeID()) {
            inputRole = CFEqual(roleV, CFSTR("AXTextField")) || CFEqual(roleV, CFSTR("AXTextArea")) ||
                CFEqual(roleV, CFSTR("AXSearchField")) || CFEqual(roleV, CFSTR("AXComboBox"));
        }
        if (press || inputRole) refNo = refs_add(refs, el);
    }

    CFTypeRef v;
    sb_addc(b, '{');
    if (refNo > 0) {
        char rb[32];
        snprintf(rb, sizeof rb, "\"ref\":\"e%d\",", refNo);
        sb_adds(b, rb);
    }

    sb_adds(b, "\"role\":");
    sb_add_text(b, roleV);
    if (roleV) CFRelease(roleV);

    sb_adds(b, ",\"subrole\":");
    v = ax_get(el, kAXSubroleAttribute);
    sb_add_text(b, v);
    if (v) CFRelease(v);

    sb_adds(b, ",\"title\":");
    v = ax_get(el, kAXTitleAttribute);
    sb_add_text(b, v);
    if (v) CFRelease(v);

    sb_adds(b, ",\"description\":");
    v = ax_get(el, kAXDescriptionAttribute);
    sb_add_text(b, v);
    if (v) CFRelease(v);

    sb_adds(b, ",\"value\":");
    v = ax_get(el, kAXValueAttribute);
    sb_add_text(b, v);
    if (v) CFRelease(v);

    sb_adds(b, ",\"identifier\":");
    v = ax_get(el, kAXIdentifierAttribute);
    sb_add_text(b, v);
    if (v) CFRelease(v);

    sb_adds(b, ",\"enabled\":");
    v = ax_get(el, kAXEnabledAttribute);
    if (v && CFGetTypeID(v) == CFBooleanGetTypeID()) {
        sb_adds(b, CFBooleanGetValue((CFBooleanRef)v) ? "true" : "false");
    } else {
        sb_adds(b, "null");
    }
    if (v) CFRelease(v);

    sb_adds(b, ",\"bounds\":");
    sb_add_bounds(b, el);

    sb_adds(b, ",\"actions\":[");
    if (acts) {
        CFIndex an = CFArrayGetCount(acts);
        for (CFIndex i = 0; i < an; i++) {
            if (i) sb_addc(b, ',');
            size_t n = 0;
            char *s = cfstr_utf8((CFStringRef)CFArrayGetValueAtIndex(acts, i), &n);
            if (s) {
                sb_add_quoted(b, s, n);
                free(s);
            } else {
                sb_adds(b, "null");
            }
        }
        CFRelease(acts);
    }
    sb_addc(b, ']');

    if (depth < maxDepth) {
        CFTypeRef kids = ax_get(el, kAXChildrenAttribute);
        if (kids && CFGetTypeID(kids) == CFArrayGetTypeID()) {
            CFArrayRef arr = (CFArrayRef)kids;
            CFIndex kn = CFArrayGetCount(arr);
            sb_adds(b, ",\"children\":[");
            for (CFIndex i = 0; i < kn; i++) {
                if (*count >= maxNodes) {
                    *truncated = 1;
                    break;
                }
                if (i) sb_addc(b, ',');
                ax_dump(b, (AXUIElementRef)CFArrayGetValueAtIndex(arr, i),
                        depth + 1, maxDepth, count, maxNodes, truncated, refs);
            }
            sb_addc(b, ']');
        }
        if (kids) CFRelease(kids);
    }

    sb_addc(b, '}');
}

static uint32_t ax_window_id(AXUIElementRef w);

// tachi_computer_snapshot_json 读一个应用每个窗口的辅助功能树，返回 JSON：
// {"windows":[{"window_id","title","bounds","root","nodes","truncated"}]}
// 可操作元素带 "ref":"eN"，这些元素的 AXUIElementRef 保留住并按编号放进 out_elems
// （调用方负责 free(out_elems) 并对每个条目 tachi_ax_release）。
//
// 消息超时必须在每次跨进程调用前设上：一个卡死的 app 会让一次 AX 读取阻塞默认的 6 秒
// 以上，而这条调用发生在后台 goroutine 里——它阻塞住的是工具调用，不是主线程。
static char *tachi_computer_snapshot_json(int32_t pid, int maxNodes, int maxDepth,
                                          void ***out_elems, int *out_count) {
    tachi_sb b;
    sb_init(&b);
    sb_adds(&b, "{\"windows\":[");
    // out_elems == NULL 表示「只要树的 JSON，不要编号/句柄」（指纹用）：不进 refs 分配，
    // ax_dump 传 NULL refs 就不会给节点加 ref，也不会 retain 任何元素。
    tachi_refs refs;
    tachi_refs *refsPtr = NULL;
    if (out_elems) {
        refs_init(&refs, maxNodes + 1);
        refsPtr = &refs;
    }

    AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
    if (app) {
        AXUIElementSetMessagingTimeout(app, 2.0);
        CFTypeRef wins = ax_get(app, kAXWindowsAttribute);
        if (wins && CFGetTypeID(wins) == CFArrayGetTypeID()) {
            CFArrayRef arr = (CFArrayRef)wins;
            CFIndex n = CFArrayGetCount(arr);
            for (CFIndex i = 0; i < n; i++) {
                AXUIElementRef w = (AXUIElementRef)CFArrayGetValueAtIndex(arr, i);
                if (i) sb_addc(&b, ',');
                AXUIElementSetMessagingTimeout(w, 2.0);
                sb_addc(&b, '{');

                uint32_t axwid = ax_window_id(w);
                if (axwid != 0) {
                    sb_adds(&b, "\"window_id\":");
                    sb_addi(&b, (int64_t)axwid);
                    sb_addc(&b, ',');
                }

                sb_adds(&b, "\"title\":");
                CFTypeRef t = ax_get(w, kAXTitleAttribute);
                sb_add_text(&b, t);
                if (t) CFRelease(t);

                sb_adds(&b, ",\"bounds\":");
                sb_add_bounds(&b, w);

                sb_adds(&b, ",\"root\":");
                int count = 0;
                int truncated = 0;
                ax_dump(&b, w, 0, maxDepth, &count, maxNodes, &truncated, refsPtr);

                sb_adds(&b, ",\"nodes\":");
                sb_addi(&b, count);
                sb_adds(&b, ",\"truncated\":");
                sb_adds(&b, truncated ? "true" : "false");
                sb_addc(&b, '}');
            }
            CFRelease(wins);
        }
        CFRelease(app);
    }

    sb_adds(&b, "]}");
    if (out_elems) {
        *out_elems = refs.items;
        if (out_count) *out_count = refs.n;
    } else if (out_count) {
        *out_count = 0;
    }
    return sb_finish(&b);
}

// ── 窗口列表 ────────────────────────────────────────────────────────────────

static void sb_add_bundle(tachi_sb *b, pid_t pid) {
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    NSRunningApplication *ra = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
    NSString *bid = ra ? ra.bundleIdentifier : nil;
    if (bid) {
        const char *u = [bid UTF8String];
        sb_add_quoted(b, u, strlen(u));
    } else {
        sb_adds(b, "null");
    }
    [pool drain];
}

static double dict_double(CFDictionaryRef d, CFStringRef key) {
    CFNumberRef n = (CFNumberRef)CFDictionaryGetValue(d, key);
    double v = 0;
    if (n && CFNumberGetValue(n, kCFNumberDoubleType, &v)) return v;
    return 0;
}

static long long dict_int(CFDictionaryRef d, CFStringRef key) {
    CFNumberRef n = (CFNumberRef)CFDictionaryGetValue(d, key);
    long long v = 0;
    if (n) CFNumberGetValue(n, kCFNumberLongLongType, &v);
    return v;
}

static char *tachi_computer_windows_json(void) {
    tachi_sb b;
    sb_init(&b);
    sb_addc(&b, '[');

    CFArrayRef list = CGWindowListCopyWindowInfo(
        kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
    if (list) {
        CFIndex n = CFArrayGetCount(list);
        int first = 1;
        for (CFIndex i = 0; i < n; i++) {
            CFDictionaryRef d = (CFDictionaryRef)CFArrayGetValueAtIndex(list, i);
            if (!d || CFGetTypeID(d) != CFDictionaryGetTypeID()) continue;
            long long pid = dict_int(d, kCGWindowOwnerPID);
            if (!first) sb_addc(&b, ',');
            first = 0;
            sb_addc(&b, '{');
            sb_adds(&b, "\"id\":");
            sb_addi(&b, dict_int(d, kCGWindowNumber));
            sb_adds(&b, ",\"pid\":");
            sb_addi(&b, pid);
            sb_adds(&b, ",\"app\":");
            sb_add_text(&b, CFDictionaryGetValue(d, kCGWindowOwnerName));
            sb_adds(&b, ",\"bundle\":");
            sb_add_bundle(&b, (pid_t)pid);
            sb_adds(&b, ",\"title\":");
            sb_add_text(&b, CFDictionaryGetValue(d, kCGWindowName));
            sb_adds(&b, ",\"layer\":");
            sb_addi(&b, dict_int(d, kCGWindowLayer));
            CFBooleanRef on = (CFBooleanRef)CFDictionaryGetValue(d, kCGWindowIsOnscreen);
            sb_adds(&b, ",\"onScreen\":");
            sb_adds(&b, (on && CFBooleanGetValue(on)) ? "true" : "false");
            CFDictionaryRef bounds = (CFDictionaryRef)CFDictionaryGetValue(d, kCGWindowBounds);
            if (bounds && CFGetTypeID(bounds) == CFDictionaryGetTypeID()) {
                sb_adds(&b, ",\"x\":");
                sb_addf(&b, dict_double(bounds, CFSTR("X")));
                sb_adds(&b, ",\"y\":");
                sb_addf(&b, dict_double(bounds, CFSTR("Y")));
                sb_adds(&b, ",\"width\":");
                sb_addf(&b, dict_double(bounds, CFSTR("Width")));
                sb_adds(&b, ",\"height\":");
                sb_addf(&b, dict_double(bounds, CFSTR("Height")));
            }
            sb_addc(&b, '}');
        }
        CFRelease(list);
    }

    sb_addc(&b, ']');
    return sb_finish(&b);
}

// ── 权限与动作 ──────────────────────────────────────────────────────────────

static void tachi_computer_status(int *ax, int *screen) {
    *ax = AXIsProcessTrusted() ? 1 : 0;
    *screen = CGPreflightScreenCaptureAccess() ? 1 : 0;
}


static void tachi_computer_free(void *p) { free(p); }

// ── 元素句柄上的操作 ────────────────────────────────────────────────────────

static int32_t tachi_ax_has_action(void *handle, const char *name) {
    AXUIElementRef el = (AXUIElementRef)handle;
    if (!el) return 0;
    AXUIElementSetMessagingTimeout(el, 2.0);
    CFArrayRef acts = NULL;
    if (AXUIElementCopyActionNames(el, &acts) != kAXErrorSuccess || !acts) return 0;
    CFStringRef want = CFStringCreateWithCString(NULL, name, kCFStringEncodingUTF8);
    int found = 0;
    CFIndex n = CFArrayGetCount(acts);
    for (CFIndex i = 0; i < n; i++) {
        if (want && CFEqual(CFArrayGetValueAtIndex(acts, i), want)) { found = 1; break; }
    }
    if (want) CFRelease(want);
    CFRelease(acts);
    return found;
}

static int32_t tachi_ax_press(void *handle) {
    AXUIElementRef el = (AXUIElementRef)handle;
    if (!el) return -1;
    AXUIElementSetMessagingTimeout(el, 2.0);
    return (int32_t)AXUIElementPerformAction(el, kAXPressAction);
}

static int32_t tachi_ax_set_value(void *handle, const char *text) {
    AXUIElementRef el = (AXUIElementRef)handle;
    if (!el) return -1;
    CFStringRef s = CFStringCreateWithCString(NULL, text, kCFStringEncodingUTF8);
    if (!s) return -1;
    AXUIElementSetMessagingTimeout(el, 2.0);
    AXError e = AXUIElementSetAttributeValue(el, kAXValueAttribute, s);
    CFRelease(s);
    return (int32_t)e;
}

static int32_t tachi_ax_center(void *handle, double *x, double *y) {
    AXUIElementRef el = (AXUIElementRef)handle;
    if (!el) return -1;
    AXUIElementSetMessagingTimeout(el, 2.0);
    CGPoint pt = {0, 0};
    CGSize sz = {0, 0};
    if (!ax_bounds(el, &pt, &sz)) return -1;
    *x = pt.x + sz.width / 2.0;
    *y = pt.y + sz.height / 2.0;
    return 0;
}

static void tachi_ax_release(void *handle) {
    if (handle) CFRelease((CFTypeRef)handle);
}

// ── 菜单栏 ──────────────────────────────────────────────────────────────────

static int32_t tachi_input_key(int32_t keycode, uint64_t mods);

// ax_role_is 回答元素的 AXRole 是不是 role。
static bool ax_role_is(AXUIElementRef el, CFStringRef role) {
    CFTypeRef r = ax_get(el, kAXRoleAttribute);
    bool ok = r && CFGetTypeID(r) == CFStringGetTypeID() && CFEqual(r, role);
    if (r) CFRelease(r);
    return ok;
}

// ax_append_title 把元素标题追加进「这一层有哪些」的提示串（给「没找到」的报错用）。
static void ax_append_title(char *buf, size_t len, AXUIElementRef el) {
    if (!buf || len == 0) return;
    CFTypeRef t = ax_get(el, kAXTitleAttribute);
    if (!t || CFGetTypeID(t) != CFStringGetTypeID()) {
        if (t) CFRelease(t);
        return;
    }
    size_t n = 0;
    char *s = cfstr_utf8((CFStringRef)t, &n);
    CFRelease(t);
    if (!s) return;
    if (n == 0) { // 分隔线：没有标题，不列
        free(s);
        return;
    }
    size_t used = strlen(buf);
    if (used + 4 < len) {
        if (used) {
            snprintf(buf + used, len - used, " / ");
            used = strlen(buf);
        }
        snprintf(buf + used, len - used, "%.*s", (int)(n > 80 ? 80 : n), s);
    }
    free(s);
}

// ax_find_child_titled 按标题找 parent 的子元素（第一个相等的；wantRole 非 NULL 时只在这个角色
// 里找）。返回 retain 过的引用（调用方 CFRelease）；没找到时把这一层现有的标题写进 avail。
static AXUIElementRef ax_find_child_titled(AXUIElementRef parent, CFStringRef wantRole,
                                           const char *want, char *avail, size_t availLen) {
    if (avail && availLen) avail[0] = '\0';
    CFTypeRef kids = ax_get(parent, kAXChildrenAttribute);
    if (!kids || CFGetTypeID(kids) != CFArrayGetTypeID()) {
        if (kids) CFRelease(kids);
        return NULL;
    }
    CFStringRef ws = CFStringCreateWithCString(NULL, want, kCFStringEncodingUTF8);
    AXUIElementRef found = NULL;
    CFArrayRef arr = (CFArrayRef)kids;
    CFIndex n = CFArrayGetCount(arr);
    for (CFIndex i = 0; i < n; i++) {
        CFTypeRef item = CFArrayGetValueAtIndex(arr, i);
        if (!item || CFGetTypeID(item) != AXUIElementGetTypeID()) continue;
        AXUIElementRef el = (AXUIElementRef)item;
        AXUIElementSetMessagingTimeout(el, 2.0);
        if (wantRole && !ax_role_is(el, wantRole)) continue;
        CFTypeRef t = ax_get(el, kAXTitleAttribute);
        if (t && ws && CFGetTypeID(t) == CFStringGetTypeID() &&
            CFStringCompare((CFStringRef)t, ws, 0) == kCFCompareEqualTo) {
            CFRetain(el);
            found = el;
            if (t) CFRelease(t);
            break;
        }
        if (t) CFRelease(t);
        ax_append_title(avail, availLen, el);
    }
    if (ws) CFRelease(ws);
    CFRelease(kids);
    return found;
}

// ax_menu_of 取菜单栏项 / 菜单项下面的那个 AXMenu（菜单本体）。
static AXUIElementRef ax_menu_of(AXUIElementRef el) {
    CFTypeRef kids = ax_get(el, kAXChildrenAttribute);
    if (!kids || CFGetTypeID(kids) != CFArrayGetTypeID()) {
        if (kids) CFRelease(kids);
        return NULL;
    }
    AXUIElementRef menu = NULL;
    CFArrayRef arr = (CFArrayRef)kids;
    for (CFIndex i = 0; i < CFArrayGetCount(arr); i++) {
        CFTypeRef c = CFArrayGetValueAtIndex(arr, i);
        if (!c || CFGetTypeID(c) != AXUIElementGetTypeID()) continue;
        if (ax_role_is((AXUIElementRef)c, kAXMenuRole)) {
            CFRetain(c);
            menu = (AXUIElementRef)c;
            break;
        }
    }
    CFRelease(kids);
    return menu;
}

// tachi_ax_menu_press 按下应用菜单栏里的一项。path 是 '\x1f' 分隔的标题路径：第一段是菜单栏上
// 的菜单名（"棋步"），之后是菜单里的项（"放弃"），嵌套子菜单再往后加（"File/Export/PDF"）。
// 菜单项是懒加载的——不打开菜单就看不到，所以先 AXPress 打开菜单栏项，再逐级按标题找，最后
// 一项 AXPress。找不到/被禁用/调用失败时把那一层现有的标题写进 errbuf 并关掉打开的菜单。
// 返回 0 成功，-1 失败。
static int32_t tachi_ax_menu_press(int32_t pid, const char *path, char *errbuf, int errlen) {
    if (errbuf && errlen > 0) errbuf[0] = '\0';
    char *copy = strdup(path ? path : "");
    if (!copy) return -1;
    char *parts[8];
    int nparts = 0;
    char *p = copy;
    while (p && nparts < 8) {
        parts[nparts++] = p;
        char *sep = strchr(p, '\x1f');
        if (sep) {
            *sep = '\0';
            p = sep + 1;
        } else {
            p = NULL;
        }
    }
    int32_t rc = -1;
    int menuOpen = 0;
    char avail[512];
    if (nparts < 2) {
        if (errbuf && errlen > 0)
            snprintf(errbuf, errlen, "menu_path needs at least a menu bar title and an item title, e.g. 棋步 -> 放弃");
        goto done;
    }
    AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
    if (!app) {
        if (errbuf && errlen > 0) snprintf(errbuf, errlen, "cannot open the app (pid %d)", pid);
        goto done;
    }
    AXUIElementSetMessagingTimeout(app, 2.0);
    CFTypeRef barV = ax_get(app, kAXMenuBarAttribute);
    if (!barV || CFGetTypeID(barV) != AXUIElementGetTypeID()) {
        if (errbuf && errlen > 0) snprintf(errbuf, errlen, "the app exposes no menu bar (it may not be launched by a user session)");
        if (barV) CFRelease(barV);
        CFRelease(app);
        goto done;
    }
    AXUIElementRef bar = (AXUIElementRef)barV;
    AXUIElementSetMessagingTimeout(bar, 2.0);
    AXUIElementRef cur = ax_find_child_titled(bar, kAXMenuBarItemRole, parts[0], avail, sizeof avail);
    CFRelease(bar);
    CFRelease(app);
    if (!cur) {
        if (errbuf && errlen > 0)
            snprintf(errbuf, errlen, "menu bar has no menu titled \"%s\" (it has: %s)", parts[0], avail[0] ? avail : "none");
        goto done;
    }
    AXUIElementSetMessagingTimeout(cur, 2.0);
    AXUIElementPerformAction(cur, kAXPressAction); // 打开菜单：懒加载的菜单项这时才出现
    menuOpen = 1;
    usleep(150000);
    for (int i = 1; i < nparts; i++) {
        AXUIElementRef menu = ax_menu_of(cur);
        if (!menu) {
            if (errbuf && errlen > 0)
                snprintf(errbuf, errlen, "menu \"%s\" has no items right now", parts[i-1]);
            CFRelease(cur);
            goto done;
        }
        AXUIElementRef next = ax_find_child_titled(menu, kAXMenuItemRole, parts[i], avail, sizeof avail);
        CFRelease(menu);
        if (!next) {
            if (errbuf && errlen > 0)
                snprintf(errbuf, errlen, "menu \"%s\" has no item titled \"%s\" (it has: %s)",
                         parts[i-1], parts[i], avail[0] ? avail : "none");
            CFRelease(cur);
            goto done;
        }
        CFRelease(cur);
        cur = next;
        AXUIElementSetMessagingTimeout(cur, 2.0);
        if (i == nparts - 1) {
            CFTypeRef en = ax_get(cur, kAXEnabledAttribute);
            bool enabled = true;
            if (en && CFGetTypeID(en) == CFBooleanGetTypeID()) enabled = CFBooleanGetValue((CFBooleanRef)en);
            if (en) CFRelease(en);
            AXError e = AXUIElementPerformAction(cur, kAXPressAction);
            if (e != kAXErrorSuccess) {
                if (errbuf && errlen > 0)
                    snprintf(errbuf, errlen, "pressing menu item \"%s\" failed (AX error %d%s)", parts[i], (int)e,
                             enabled ? "" : ", it reports disabled");
            } else {
                rc = 0;
                menuOpen = 0;
            }
            usleep(80000);
        } else {
            AXUIElementPerformAction(cur, kAXPressAction); // 打开子菜单
            usleep(120000);
        }
    }
    CFRelease(cur);
done:
    if (menuOpen) {
        // 失败时菜单可能还开着：按一下 Escape 收掉，别把一个展开的菜单留在屏幕上。
        tachi_input_key(53, 0);
        usleep(80000);
    }
    free(copy);
    return rc;
}

// ── 合成输入 ────────────────────────────────────────────────────────────────

// 我们合成的事件带一个 user-data 魔数：活动监听凭它把「自己打的字/点的鼠标」和用户的
// 真动作分开（少了它，每个动作都会触发「用户活动」而把自己暂停）。
#define TACHI_SYNTHETIC_UD 0x54414348LL

// 用 kCGEventSourceStatePrivate 隔离合成事件源：不继承物理 HID 的修饰键状态，也不会被
// 上一次合成组合键留在 HID 里的 Cmd/Shift 等标志污染到后续的回车、点击或打字。
// 同时在事件源上也打上 TACHI_SYNTHETIC_UD，确保系统派生的关联事件也带合成标记。
static CGEventSourceRef tachi_event_source(void) {
    CGEventSourceRef src = CGEventSourceCreate(kCGEventSourceStatePrivate);
    if (src) CGEventSourceSetUserData(src, TACHI_SYNTHETIC_UD);
    return src;
}

static void tachi_mark(CGEventRef e) {
    if (e) CGEventSetIntegerValueField(e, kCGEventSourceUserData, TACHI_SYNTHETIC_UD);
}

static void tachi_post_move(CGEventSourceRef src, CGPoint pt) {
    CGEventRef e = CGEventCreateMouseEvent(src, kCGEventMouseMoved, pt, kCGMouseButtonLeft);
    if (e) { CGEventSetFlags(e, 0); tachi_mark(e); CGEventPost(kCGHIDEventTap, e); CFRelease(e); }
}

// button: 0 left, 1 right, 2 middle. count: 1 or 2 (double click).
static int32_t tachi_click_at(double x, double y, int32_t button, int32_t count) {
    if (count < 1) count = 1;
    if (count > 2) count = 2;
    CGPoint pt = CGPointMake(x, y);
    CGEventSourceRef src = tachi_event_source();
    if (!src) return -1;
    tachi_post_move(src, pt);
    usleep(20000);
    int right = (button == 1);
    int middle = (button == 2);
    CGMouseButton mb = right ? kCGMouseButtonRight : (middle ? kCGMouseButtonCenter : kCGMouseButtonLeft);
    CGEventType downType = right ? kCGEventRightMouseDown : (middle ? kCGEventOtherMouseDown : kCGEventLeftMouseDown);
    CGEventType upType = right ? kCGEventRightMouseUp : (middle ? kCGEventOtherMouseUp : kCGEventLeftMouseUp);
    for (int i = 1; i <= count; i++) {
        CGEventRef d = CGEventCreateMouseEvent(src, downType, pt, mb);
        if (!d) { CFRelease(src); return -1; }
        CGEventSetFlags(d, 0);
        CGEventSetIntegerValueField(d, kCGMouseEventClickState, i);
        tachi_mark(d);
        CGEventPost(kCGHIDEventTap, d);
        CFRelease(d);
        usleep(25000);
        CGEventRef u = CGEventCreateMouseEvent(src, upType, pt, mb);
        if (u) {
            CGEventSetFlags(u, 0);
            CGEventSetIntegerValueField(u, kCGMouseEventClickState, i);
            tachi_mark(u);
            CGEventPost(kCGHIDEventTap, u);
            CFRelease(u);
        }
        if (i < count) usleep(50000);
    }
    CFRelease(src);
    return 0;
}

static int32_t tachi_input_drag(double x1, double y1, double x2, double y2) {
    CGEventSourceRef src = tachi_event_source();
    if (!src) return -1;
    CGPoint a = CGPointMake(x1, y1);
    CGPoint b = CGPointMake(x2, y2);
    tachi_post_move(src, a);
    usleep(30000);
    CGEventRef d = CGEventCreateMouseEvent(src, kCGEventLeftMouseDown, a, kCGMouseButtonLeft);
    if (!d) { CFRelease(src); return -1; }
    CGEventSetFlags(d, 0);
    tachi_mark(d);
    CGEventPost(kCGHIDEventTap, d);
    CFRelease(d);
    usleep(30000);
    int steps = 24;
    for (int i = 1; i <= steps; i++) {
        double t = (double)i / (double)steps;
        CGPoint p = CGPointMake(x1 + (x2 - x1) * t, y1 + (y2 - y1) * t);
        CGEventRef m = CGEventCreateMouseEvent(src, kCGEventLeftMouseDragged, p, kCGMouseButtonLeft);
        if (m) { CGEventSetFlags(m, 0); tachi_mark(m); CGEventPost(kCGHIDEventTap, m); CFRelease(m); }
        usleep(10000);
    }
    CGEventRef u = CGEventCreateMouseEvent(src, kCGEventLeftMouseUp, b, kCGMouseButtonLeft);
    if (u) { CGEventSetFlags(u, 0); tachi_mark(u); CGEventPost(kCGHIDEventTap, u); CFRelease(u); }
    CFRelease(src);
    return 0;
}

static int32_t tachi_input_scroll(double x, double y, int32_t dy, int32_t dx) {
    CGEventSourceRef src = tachi_event_source();
    if (!src) return -1;
    CGPoint pt = CGPointMake(x, y);
    tachi_post_move(src, pt);
    usleep(15000);
    CGEventRef e = CGEventCreateScrollWheelEvent(src, kCGScrollEventUnitLine, 2, dy, dx);
    if (!e) { CFRelease(src); return -1; }
    CGEventSetFlags(e, 0);
    CGEventSetLocation(e, pt);
    tachi_mark(e);
    CGEventPost(kCGHIDEventTap, e);
    CFRelease(e);
    CFRelease(src);
    return 0;
}

static int32_t tachi_input_key(int32_t keycode, uint64_t mods) {
    CGEventSourceRef src = tachi_event_source();
    if (!src) return -1;
    CGEventFlags flags = (CGEventFlags)mods;
    CGEventRef kd = CGEventCreateKeyboardEvent(src, (CGKeyCode)keycode, true);
    if (!kd) { CFRelease(src); return -1; }
    CGEventSetFlags(kd, flags);
    tachi_mark(kd);
    CGEventPost(kCGHIDEventTap, kd);
    CFRelease(kd);
    usleep(20000);
    CGEventRef ku = CGEventCreateKeyboardEvent(src, (CGKeyCode)keycode, false);
    if (ku) {
        CGEventSetFlags(ku, flags);
        tachi_mark(ku);
        CGEventPost(kCGHIDEventTap, ku);
        CFRelease(ku);
    }
    if (flags) {
        // 组合键发完后显式发一次 flags=0 的 FlagsChanged，清掉窗口服务器 / 应用侧
        // NSEvent.modifierFlags 里残留的修饰键，否则紧接着的回车或点击在 Safari 等应用里
        // 会被当成 Cmd+Return / Cmd+Click（在后台新开标签页）。
        usleep(10000);
        CGKeyCode modCode = 55; // kVK_Command
        if (flags & kCGEventFlagMaskCommand) modCode = 55;
        else if (flags & kCGEventFlagMaskShift) modCode = 56;
        else if (flags & kCGEventFlagMaskAlternate) modCode = 58;
        else if (flags & kCGEventFlagMaskControl) modCode = 59;
        CGEventRef fc = CGEventCreateKeyboardEvent(src, modCode, false);
        if (fc) {
            CGEventSetType(fc, kCGEventFlagsChanged);
            CGEventSetFlags(fc, 0);
            tachi_mark(fc);
            CGEventPost(kCGHIDEventTap, fc);
            CFRelease(fc);
        }
    }
    CFRelease(src);
    return 0;
}

// tachi_input_type 把一串 UTF-8 文本当键盘输入送出去（Unicode 字符事件，绕开输入法组字）。
static int32_t tachi_input_type(const char *utf8) {
    CFStringRef str = CFStringCreateWithCString(NULL, utf8, kCFStringEncodingUTF8);
    if (!str) return -1;
    CFIndex len = CFStringGetLength(str);
    if (len == 0) { CFRelease(str); return 0; }
    UniChar *buf = (UniChar *)malloc(sizeof(UniChar) * (size_t)len);
    if (!buf) { CFRelease(str); return -1; }
    CFStringGetCharacters(str, CFRangeMake(0, len), buf);
    CFRelease(str);
    CGEventSourceRef src = tachi_event_source();
    if (!src) { free(buf); return -1; }
    CFIndex i = 0;
    while (i < len) {
        CFIndex n = len - i;
        if (n > 20) n = 20;
        CGEventRef kd = CGEventCreateKeyboardEvent(src, 0, true);
        if (!kd) break;
        CGEventSetFlags(kd, 0);
        CGEventKeyboardSetUnicodeString(kd, (UniCharCount)n, buf + i);
        tachi_mark(kd);
        CGEventPost(kCGHIDEventTap, kd);
        CFRelease(kd);
        usleep(8000);
        CGEventRef ku = CGEventCreateKeyboardEvent(src, 0, false);
        if (ku) {
            CGEventSetFlags(ku, 0);
            CGEventKeyboardSetUnicodeString(ku, (UniCharCount)n, buf + i);
            tachi_mark(ku);
            CGEventPost(kCGHIDEventTap, ku);
            CFRelease(ku);
        }
        usleep(12000);
        i += n;
    }
    free(buf);
    CFRelease(src);
    return 0;
}

// tachi_input_post_type 和 tachi_input_type 一样是 Unicode 键盘事件，但用 CGEventPostToPid 直接
// 投给目标进程：目标应用不在前台也能收到（落在它自己的焦点窗口 / first responder 上），
// 不改变前台应用、不动指针。同样的魔数标记（活动监听不把自己的事件当用户活动）。
static int32_t tachi_input_post_type(int32_t pid, const char *utf8) {
    if (pid <= 0) return -1;
    CFStringRef str = CFStringCreateWithCString(NULL, utf8, kCFStringEncodingUTF8);
    if (!str) return -1;
    CFIndex len = CFStringGetLength(str);
    if (len == 0) { CFRelease(str); return 0; }
    UniChar *buf = (UniChar *)malloc(sizeof(UniChar) * (size_t)len);
    if (!buf) { CFRelease(str); return -1; }
    CFStringGetCharacters(str, CFRangeMake(0, len), buf);
    CFRelease(str);
    CGEventSourceRef src = tachi_event_source();
    if (!src) { free(buf); return -1; }
    CFIndex i = 0;
    while (i < len) {
        CFIndex n = len - i;
        if (n > 20) n = 20;
        CGEventRef kd = CGEventCreateKeyboardEvent(src, 0, true);
        if (!kd) break;
        CGEventSetFlags(kd, 0);
        CGEventKeyboardSetUnicodeString(kd, (UniCharCount)n, buf + i);
        tachi_mark(kd);
        CGEventPostToPid((pid_t)pid, kd);
        CFRelease(kd);
        usleep(8000);
        CGEventRef ku = CGEventCreateKeyboardEvent(src, 0, false);
        if (ku) {
            CGEventSetFlags(ku, 0);
            CGEventKeyboardSetUnicodeString(ku, (UniCharCount)n, buf + i);
            tachi_mark(ku);
            CGEventPostToPid((pid_t)pid, ku);
            CFRelease(ku);
        }
        usleep(12000);
        i += n;
    }
    free(buf);
    CFRelease(src);
    return 0;
}

// ax_window_of_element 找元素所属的 AXWindow（先试 AXWindow 属性，不行就沿 AXParent 往上
// 找 AXWindow 角色）。返回 retain 过的引用，找不到返回 NULL。
static AXUIElementRef ax_window_of_element(AXUIElementRef el) {
    CFTypeRef w = ax_get(el, CFSTR("AXWindow"));
    if (w && CFGetTypeID(w) == AXUIElementGetTypeID()) return (AXUIElementRef)w;
    if (w) CFRelease(w);
    AXUIElementRef cur = el;
    CFRetain(cur);
    for (int i = 0; i < 30; i++) {
        if (ax_role_is(cur, kAXWindowRole)) return cur;
        CFTypeRef parent = ax_get(cur, kAXParentAttribute);
        CFRelease(cur);
        if (!parent || CFGetTypeID(parent) != AXUIElementGetTypeID()) {
            if (parent) CFRelease(parent);
            return NULL;
        }
        cur = (AXUIElementRef)parent;
    }
    CFRelease(cur);
    return NULL;
}

// ax_window_id 通过 ApplicationServices 的 _AXUIElementGetWindow 取 AXWindow 对应的
// CGWindowID（与窗口服务器的 window_id 同一空间）。运行时 dlsym 查找，找不到或失败返回 0。
typedef AXError (*tachi_ax_get_window_fn)(AXUIElementRef, CGWindowID *);
static uint32_t ax_window_id(AXUIElementRef w) {
    static tachi_ax_get_window_fn fn = NULL;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        fn = (tachi_ax_get_window_fn)dlsym(RTLD_DEFAULT, "_AXUIElementGetWindow");
    });
    if (!fn || !w) return 0;
    CGWindowID wid = 0;
    if (fn(w, &wid) == kAXErrorSuccess && wid != 0) return (uint32_t)wid;
    return 0;
}

// tachi_norm_title 去掉窗口标题首尾的装饰符（如 Chrome 播音频时在 CG 标题加的 “...”🔊），
// 只作兜底标题比对用。
static NSString *tachi_norm_title(NSString *s) {
    if (!s) return @"";
    NSCharacterSet *ws = [NSCharacterSet whitespaceAndNewlineCharacterSet];
    NSString *cur = [s stringByTrimmingCharactersInSet:ws];
    NSArray<NSString *> *affixes = @[@"🔊", @"🔇", @"🔉", @"🔈", @"“", @"”", @"\"", @"'"];
    BOOL changed = YES;
    while (changed && cur.length > 0) {
        changed = NO;
        cur = [cur stringByTrimmingCharactersInSet:ws];
        for (NSString *a in affixes) {
            if ([cur hasPrefix:a]) {
                cur = [cur substringFromIndex:a.length];
                changed = YES;
            }
            if ([cur hasSuffix:a]) {
                cur = [cur substringToIndex:cur.length - a.length];
                changed = YES;
            }
        }
    }
    return [cur stringByTrimmingCharactersInSet:ws];
}

// ax_titles_compat 判断 CG 标题与 AX 标题是否兼容（剥掉首尾引号/喇叭图标后相等或互相包含）。
static int ax_titles_compat(CFStringRef axTitle, CFStringRef want) {
    if (!axTitle || !want) return 1;
    if (CFEqual(axTitle, want)) return 1;
    if (CFStringFind(axTitle, want, 0).location != kCFNotFound ||
        CFStringFind(want, axTitle, 0).location != kCFNotFound) {
        return 1;
    }
    @autoreleasepool {
        NSString *a = tachi_norm_title((__bridge NSString *)axTitle);
        NSString *b = tachi_norm_title((__bridge NSString *)want);
        if (a.length == 0 || b.length == 0) return 1;
        if ([a isEqualToString:b]) return 1;
        return ([a rangeOfString:b].location != NSNotFound ||
                [b rangeOfString:a].location != NSNotFound) ? 1 : 0;
    }
}

// C 可调用包装，给单测直接验算标题兼容口径。
static int32_t tachi_titles_compat_utf8(const char *axUTF8, const char *wantUTF8) {
    CFStringRef a = axUTF8 ? CFStringCreateWithCString(NULL, axUTF8, kCFStringEncodingUTF8) : NULL;
    CFStringRef b = wantUTF8 ? CFStringCreateWithCString(NULL, wantUTF8, kCFStringEncodingUTF8) : NULL;
    int32_t r = ax_titles_compat(a, b);
    if (a) CFRelease(a);
    if (b) CFRelease(b);
    return r;
}

// ax_window_is 判断 AXWindow 是不是 win 描述的那个窗口：优先用 CGWindowID 精确比对
// （避免 Chrome 播音频等场景下 CG 标题带 “...”🔊、AX 标题带「- 正在播放音频 - Google Chrome」
// 导致同一个窗口误判）；取不到窗口号时再落回位置/大小差之和 <= 8 + 规范化标题兼容比对。
static int ax_window_is(AXUIElementRef w, uint32_t winID, const char *title, double x, double y, double width, double height) {
    if (winID != 0) {
        uint32_t got = ax_window_id(w);
        if (got != 0) return got == winID ? 1 : 0;
    }
    CGPoint pt = {0, 0};
    CGSize sz = {0, 0};
    if (!ax_bounds(w, &pt, &sz)) return 0;
    double d = fabs(pt.x - x) + fabs(pt.y - y) + fabs(sz.width - width) + fabs(sz.height - height);
    if (d > 8.0) return 0;
    if (title && title[0]) {
        CFTypeRef t = ax_get(w, kAXTitleAttribute);
        CFStringRef want = CFStringCreateWithCString(NULL, title, kCFStringEncodingUTF8);
        int ok = 1;
        if (t && want && CFGetTypeID(t) == CFStringGetTypeID()) {
            ok = ax_titles_compat((CFStringRef)t, want);
        }
        if (want) CFRelease(want);
        if (t) CFRelease(t);
        if (!ok) return 0;
    }
    return 1;
}

// tachi_ax_press_at_point 对 pid 的应用做一次按坐标的辅助功能命中测试，找到的控件有 AXPress
// 就按下去。这是「不激活应用、不动指针」的点击：AX 按应用自身算坐标，别的应用的窗口盖在上面
// 也能命中。但同一应用的窗口层级归它自己算：目标窗口上面盖着它自己的弹窗/面板时，命中的
// 是上面那个窗口里的控件——所以命中后拿控件所属的 AXWindow 和 win（winID/title/wx/wy/ww/wh）
// 比一下，不是它就连按都不按、把那个窗口的标题写进 desc 返回 4（调用方按老规矩让模型改快照
// 那个窗口）。返回 0 成功；1 该点没有这个应用的控件；2 控件没有 AXPress；3 AXPress 失败；
// 4 命中的控件属于同一应用的另一个窗口（desc = 那个窗口的标题）。成功时 desc 是控件的
// 「角色 "标题"」。
static int32_t tachi_ax_press_at_point(int32_t pid, double x, double y,
                                       uint32_t winID, const char *title, double wx, double wy, double ww, double wh,
                                       char *desc, size_t descLen) {
    if (desc && descLen) desc[0] = 0;
    if (pid <= 0) return 1;
    AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
    if (!app) return 1;
    AXUIElementSetMessagingTimeout(app, 2.0);
    AXUIElementRef el = NULL;
    AXError e = AXUIElementCopyElementAtPosition(app, (float)x, (float)y, &el);
    CFRelease(app);
    if (e != kAXErrorSuccess || !el) return 1;
    AXUIElementSetMessagingTimeout(el, 2.0);

    // 窗口归属校验先做：命中的控件必须属于 win 这个窗口，而不是同应用盖在它上面的另一个
    // 窗口（AX 的应用级命中测试按它自己的窗口层级算）。不是就返回 4，desc 写那个窗口的标题。
    AXUIElementRef elwin = ax_window_of_element(el);
    if (elwin) {
        int match = ax_window_is(elwin, winID, title, wx, wy, ww, wh);
        if (!match) {
            if (desc && descLen) {
                CFTypeRef wt = ax_get(elwin, kAXTitleAttribute);
                if (wt && CFGetTypeID(wt) == CFStringGetTypeID()) {
                    CFStringGetCString((CFStringRef)wt, desc, descLen, kCFStringEncodingUTF8);
                }
                if (wt) CFRelease(wt);
            }
            CFRelease(elwin);
            CFRelease(el);
            return 4;
        }
        CFRelease(elwin);
    }

    if (desc && descLen) {
        char role[64] = "";
        char label[120] = "";
        CFTypeRef rv = ax_get(el, kAXRoleAttribute);
        if (rv && CFGetTypeID(rv) == CFStringGetTypeID()) {
            CFStringGetCString((CFStringRef)rv, role, sizeof role, kCFStringEncodingUTF8);
        }
        if (rv) CFRelease(rv);
        CFTypeRef lv = ax_get(el, kAXTitleAttribute);
        if (!lv || CFGetTypeID(lv) != CFStringGetTypeID() || CFStringGetLength((CFStringRef)lv) == 0) {
            if (lv) { CFRelease(lv); lv = NULL; }
            lv = ax_get(el, kAXDescriptionAttribute);
        }
        if (lv && CFGetTypeID(lv) == CFStringGetTypeID()) {
            CFStringGetCString((CFStringRef)lv, label, sizeof label, kCFStringEncodingUTF8);
        }
        if (lv) CFRelease(lv);
        if (label[0]) snprintf(desc, descLen, "%s \"%s\"", role[0] ? role : "element", label);
        else snprintf(desc, descLen, "%s", role[0] ? role : "element");
    }

    int press = 0;
    CFArrayRef acts = NULL;
    if (AXUIElementCopyActionNames(el, &acts) == kAXErrorSuccess && acts) {
        CFIndex n = CFArrayGetCount(acts);
        for (CFIndex i = 0; i < n; i++) {
            if (CFEqual(CFArrayGetValueAtIndex(acts, i), CFSTR("AXPress"))) { press = 1; break; }
        }
        CFRelease(acts);
    }
    if (!press) { CFRelease(el); return 2; }
    int32_t rc = (AXUIElementPerformAction(el, kAXPressAction) == kAXErrorSuccess) ? 0 : 3;
    CFRelease(el);
    return rc;
}

static int32_t tachi_frontmost_pid(void) {
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    NSRunningApplication *app = [[NSWorkspace sharedWorkspace] frontmostApplication];
    int32_t pid = app ? (int32_t)app.processIdentifier : 0;
    [pool drain];
    return pid;
}

// tachi_focused_window_matches 回答：这个应用的焦点窗口是不是 win 描述的那个窗口。
// 合成键盘输入打在焦点窗口上，所以它是「打键盘之前必须成立」的那条检查。
static int32_t tachi_focused_window_matches(int32_t pid, uint32_t winID, const char *title, double x, double y, double w, double h) {
    AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
    if (!app) return 0;
    AXUIElementSetMessagingTimeout(app, 2.0);
    CFTypeRef fw = ax_get(app, kAXFocusedWindowAttribute);
    if (!fw) { CFRelease(app); return 0; }
    int ok = ax_window_is((AXUIElementRef)fw, winID, title, x, y, w, h);
    CFRelease(fw);
    CFRelease(app);
    return ok ? 1 : 0;
}

// ax_best_window 按窗口号、标题与矩形在这个应用的 AXWindow 里挑最接近那个（retain 过，
// 调用方 CFRelease）。先按 CGWindowID 精确命中；取不到时按标题兼容 + 位置/大小差之和挑。
// 窗口激活与窗口搬运用同一套选法。
static AXUIElementRef ax_best_window(int32_t pid, uint32_t winID, const char *title, double x, double y, double w, double h) {
    AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
    if (!app) return NULL;
    AXUIElementSetMessagingTimeout(app, 2.0);
    AXUIElementRef best = NULL;
    CFTypeRef wins = ax_get(app, kAXWindowsAttribute);
    if (wins && CFGetTypeID(wins) == CFArrayGetTypeID()) {
        CFArrayRef arr = (CFArrayRef)wins;
        CFIndex n = CFArrayGetCount(arr);
        if (winID != 0) {
            for (CFIndex i = 0; i < n; i++) {
                AXUIElementRef el = (AXUIElementRef)CFArrayGetValueAtIndex(arr, i);
                if (ax_window_id(el) == winID) {
                    CFRetain(el);
                    CFRelease(wins);
                    CFRelease(app);
                    return el;
                }
            }
        }
        CFStringRef want = title ? CFStringCreateWithCString(NULL, title, kCFStringEncodingUTF8) : NULL;
        double bestScore = 1e18;
        for (CFIndex i = 0; i < n; i++) {
            AXUIElementRef el = (AXUIElementRef)CFArrayGetValueAtIndex(arr, i);
            double score = 0;
            CFTypeRef t = ax_get(el, kAXTitleAttribute);
            if (want && t && CFGetTypeID(t) == CFStringGetTypeID()) {
                if (CFEqual(t, want)) score -= 100000;
                else if (ax_titles_compat((CFStringRef)t, want)) score -= 50000;
            }
            if (t) CFRelease(t);
            CGPoint pt = {0, 0};
            CGSize sz = {0, 0};
            if (ax_bounds(el, &pt, &sz)) {
                double dx = pt.x - x, dyy = pt.y - y;
                score += (dx < 0 ? -dx : dx) + (dyy < 0 ? -dyy : dyy);
                double dw = sz.width - w, dh = sz.height - h;
                score += (dw < 0 ? -dw : dw) + (dh < 0 ? -dh : dh);
            }
            if (score < bestScore) { bestScore = score; best = el; }
        }
        if (want) CFRelease(want);
        if (best) CFRetain(best);
    }
    if (wins) CFRelease(wins);
    CFRelease(app);
    return best;
}

// tachi_input_activate 把应用带到前台并抬起其中的目标窗口（按窗口号/标题/位置最接近的那个）。
static int32_t tachi_input_activate(int32_t pid, uint32_t winID, const char *title, double x, double y, double w, double h) {
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    NSRunningApplication *ra = [NSRunningApplication runningApplicationWithProcessIdentifier:(pid_t)pid];
    if (ra) {
        [ra activateWithOptions:NSApplicationActivateAllWindows];
        usleep(120000);
    }
    AXUIElementRef best = ax_best_window(pid, winID, title, x, y, w, h);
    if (best) {
        AXUIElementSetMessagingTimeout(best, 2.0);
        AXUIElementPerformAction(best, kAXRaiseAction);
        CFRelease(best);
    }
    [pool drain];
    return 0;
}

// ── 用户活动监听（listenOnly） ──────────────────────────────────────────────

static pthread_mutex_t g_watch_mu = PTHREAD_MUTEX_INITIALIZER;
static CFMachPortRef g_watch_tap = NULL;
static CFRunLoopRef  g_watch_loop = NULL;
static int           g_watch_activity = 0;
static int           g_watch_has_anchor = 0;
static double        g_watch_ax = 0, g_watch_ay = 0;
static char          g_watch_detail[256] = "";

// 大幅移动的判据：指针离开锚点（开始/恢复操作时它所在的位置）超过 40 点。
#define TACHI_WATCH_MOVE_PT 40.0

static void tachi_watch_anchor_locked(void) {
    CGEventRef e = CGEventCreate(NULL);
    if (e) {
        CGPoint p = CGEventGetLocation(e);
        g_watch_ax = p.x;
        g_watch_ay = p.y;
        g_watch_has_anchor = 1;
        CFRelease(e);
    }
}

// tachi_watch_is_allowed_hotkey 放行电脑模式自己的全局快捷键：
// - Cmd+Shift+M（语音插话）：不该被当成「动了键盘」而暂停正在跑的动作；
// - Cmd+Alt+,（暂停/继续切换）：按它恢复时不该被监听抢先重新暂停。
static int tachi_watch_is_allowed_hotkey(CGEventRef event) {
    CGEventFlags flags = CGEventGetFlags(event);
    CGEventFlags mods = flags & (kCGEventFlagMaskCommand | kCGEventFlagMaskShift |
                                 kCGEventFlagMaskControl | kCGEventFlagMaskAlternate);
    int64_t code = CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
    UniChar ch = 0;
    UniCharCount actual = 0;
    CGEventKeyboardGetUnicodeString(event, 1, &actual, &ch);
    if (mods == (kCGEventFlagMaskCommand | kCGEventFlagMaskShift)) {
        if (code == 46) return 1; // kVK_ANSI_M
        return actual == 1 && (ch == 'm' || ch == 'M');
    }
    if (mods == (kCGEventFlagMaskCommand | kCGEventFlagMaskAlternate)) {
        if (code == 43) return 1; // kVK_ANSI_Comma
        return actual == 1 && ch == ',';
    }
    return 0;
}

static CGEventRef tachi_watch_cb(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *user) {
    if (!event) return event;
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        if (g_watch_tap) CGEventTapEnable(g_watch_tap, true);
        return event;
    }
    int64_t ud = CGEventGetIntegerValueField(event, kCGEventSourceUserData);
    if (ud == TACHI_SYNTHETIC_UD) {
        // 自己合成的还是忽略；但合成移动会把指针挪走，锚点要跟着走——否则用户随后
        // 轻轻动一下鼠标，距离仍按「旧锚点 → 新指针」算，会被误判成大幅移动而暂停。
        if (type == kCGEventMouseMoved || type == kCGEventLeftMouseDragged) {
            CGPoint p = CGEventGetLocation(event);
            pthread_mutex_lock(&g_watch_mu);
            g_watch_ax = p.x;
            g_watch_ay = p.y;
            g_watch_has_anchor = 1;
            pthread_mutex_unlock(&g_watch_mu);
        }
        return event;
    }
    int64_t pid = CGEventGetIntegerValueField(event, kCGEventSourceUnixProcessID);
    switch (type) {
    case kCGEventKeyDown: {
        if (tachi_watch_is_allowed_hotkey(event)) {
            break;
        }
        int64_t code = CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
        uint64_t flags = (uint64_t)CGEventGetFlags(event);
        pthread_mutex_lock(&g_watch_mu);
        if (!g_watch_activity) {
            snprintf(g_watch_detail, sizeof(g_watch_detail),
                     "key_down keycode=%lld flags=0x%llx src_pid=%lld ud=0x%llx",
                     (long long)code, (unsigned long long)flags, (long long)pid, (unsigned long long)ud);
        }
        g_watch_activity = 1;
        pthread_mutex_unlock(&g_watch_mu);
        break;
    }
    case kCGEventLeftMouseDown:
    case kCGEventRightMouseDown:
    case kCGEventOtherMouseDown:
    case kCGEventScrollWheel: {
        CGPoint p = CGEventGetLocation(event);
        const char *kind = (type == kCGEventScrollWheel) ? "scroll" : "mouse_down";
        pthread_mutex_lock(&g_watch_mu);
        if (!g_watch_activity) {
            snprintf(g_watch_detail, sizeof(g_watch_detail),
                     "%s type=%d pt=%.0f,%.0f src_pid=%lld ud=0x%llx",
                     kind, (int)type, p.x, p.y, (long long)pid, (unsigned long long)ud);
        }
        g_watch_activity = 1;
        pthread_mutex_unlock(&g_watch_mu);
        break;
    }
    case kCGEventMouseMoved:
    case kCGEventLeftMouseDragged: {
        CGPoint p = CGEventGetLocation(event);
        pthread_mutex_lock(&g_watch_mu);
        if (g_watch_has_anchor) {
            double dx = p.x - g_watch_ax;
            double dy = p.y - g_watch_ay;
            double dist2 = dx * dx + dy * dy;
            if (dist2 >= TACHI_WATCH_MOVE_PT * TACHI_WATCH_MOVE_PT) {
                if (!g_watch_activity) {
                    snprintf(g_watch_detail, sizeof(g_watch_detail),
                             "mouse_move type=%d from=%.0f,%.0f to=%.0f,%.0f dist=%.0f src_pid=%lld ud=0x%llx",
                             (int)type, g_watch_ax, g_watch_ay, p.x, p.y, sqrt(dist2),
                             (long long)pid, (unsigned long long)ud);
                }
                g_watch_activity = 1;
            }
        }
        pthread_mutex_unlock(&g_watch_mu);
        break;
    }
    default:
        break;
    }
    return event;
}

// tachi_watch_start 在调用线程的 run loop 上建 tap；tachi_watch_run 在同一个线程跑它。
static int32_t tachi_watch_start(void) {
    CGEventMask mask = CGEventMaskBit(kCGEventKeyDown) |
        CGEventMaskBit(kCGEventMouseMoved) |
        CGEventMaskBit(kCGEventLeftMouseDragged) |
        CGEventMaskBit(kCGEventLeftMouseDown) |
        CGEventMaskBit(kCGEventRightMouseDown) |
        CGEventMaskBit(kCGEventOtherMouseDown) |
        CGEventMaskBit(kCGEventScrollWheel);
    g_watch_tap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap,
                                   kCGEventTapOptionListenOnly, mask, tachi_watch_cb, NULL);
    if (!g_watch_tap) return -1;
    CFRunLoopSourceRef src = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, g_watch_tap, 0);
    if (!src) { CFRelease(g_watch_tap); g_watch_tap = NULL; return -1; }
    g_watch_loop = CFRunLoopGetCurrent();
    CFRunLoopAddSource(g_watch_loop, src, kCFRunLoopCommonModes);
    CFRelease(src);
    pthread_mutex_lock(&g_watch_mu);
    g_watch_activity = 0;
    g_watch_detail[0] = 0;
    tachi_watch_anchor_locked();
    pthread_mutex_unlock(&g_watch_mu);
    CGEventTapEnable(g_watch_tap, true);
    return 0;
}

static void tachi_watch_run(void) {
    if (g_watch_loop) CFRunLoopRun();
    if (g_watch_tap) { CFRelease(g_watch_tap); g_watch_tap = NULL; }
    g_watch_loop = NULL;
}

static void tachi_watch_stop(void) {
    if (g_watch_loop) CFRunLoopStop(g_watch_loop);
}

static int32_t tachi_watch_take(char *buf, size_t bufLen) {
    pthread_mutex_lock(&g_watch_mu);
    int32_t hit = g_watch_activity ? 1 : 0;
    if (hit) {
        if (buf && bufLen) {
            snprintf(buf, bufLen, "%s", g_watch_detail);
        }
        g_watch_activity = 0;
        g_watch_detail[0] = 0;
    } else if (buf && bufLen) {
        buf[0] = 0;
    }
    pthread_mutex_unlock(&g_watch_mu);
    return hit;
}

static void tachi_watch_reanchor(void) {
    pthread_mutex_lock(&g_watch_mu);
    g_watch_activity = 0;
    g_watch_detail[0] = 0;
    tachi_watch_anchor_locked();
    pthread_mutex_unlock(&g_watch_mu);
}

// ── 剪贴板（`paste` 动作：写文本 → Cmd+V → 等焦点元素确认 → 还原原剪贴板） ──────

static void *tachi_clipboard_save(void) {
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    NSPasteboard *pb = [NSPasteboard generalPasteboard];
    NSMutableArray *saved = [NSMutableArray array];
    NSArray<NSPasteboardItem *> *items = [pb pasteboardItems];
    for (NSPasteboardItem *item in items) {
        NSMutableDictionary *d = [NSMutableDictionary dictionary];
        for (NSPasteboardType type in [item types]) {
            NSData *data = [item dataForType:type];
            if (data) [d setObject:data forKey:type];
        }
        [saved addObject:d];
    }
    void *handle = (void *)CFBridgingRetain(saved);
    [pool drain];
    return handle;
}

static void tachi_clipboard_restore(void *handle) {
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    NSPasteboard *pb = [NSPasteboard generalPasteboard];
    [pb clearContents];
    if (handle) {
        NSArray *saved = (NSArray *)CFBridgingRelease(handle);
        NSMutableArray *items = [NSMutableArray array];
        for (NSDictionary *d in saved) {
            NSPasteboardItem *item = [[NSPasteboardItem alloc] init];
            for (NSString *type in d) {
                [item setData:[d objectForKey:type] forType:type];
            }
            [items addObject:item];
            [item release];
        }
        if ([items count] > 0) [pb writeObjects:items];
    }
    [pool drain];
}

static void tachi_clipboard_set_text(const char *utf8) {
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    NSString *s = [NSString stringWithUTF8String:utf8];
    if (s) {
        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        [pb clearContents];
        [pb setString:s forType:NSPasteboardTypeString];
    }
    [pool drain];
}

// tachi_ax_focused_contains: 1 = 焦点元素的 value 里已经出现这段文字；0 = 能读到值但还没有；
// -1 = 读不到焦点元素的值（此时调用方只能保守等一会儿再还原剪贴板）。
static int32_t tachi_ax_focused_contains(const char *utf8) {
    AXUIElementRef sys = AXUIElementCreateSystemWide();
    if (!sys) return -1;
    CFTypeRef fe = ax_get(sys, kAXFocusedUIElementAttribute);
    CFRelease(sys);
    if (!fe) return -1;
    AXUIElementSetMessagingTimeout((AXUIElementRef)fe, 1.0);
    CFTypeRef v = ax_get((AXUIElementRef)fe, kAXValueAttribute);
    CFRelease(fe);
    if (!v) return -1;
    int32_t result = -1;
    if (CFGetTypeID(v) == CFStringGetTypeID()) {
        CFStringRef want = CFStringCreateWithCString(NULL, utf8, kCFStringEncodingUTF8);
        if (want) {
            result = CFStringFind((CFStringRef)v, want, 0).location != kCFNotFound ? 1 : 0;
            CFRelease(want);
        }
    }
    CFRelease(v);
    return result;
}

// ── 虚拟显示器（CGVirtualDisplay：私有 API） ───────────────────────────
//
// 这几个类不在公开头文件里（CoreGraphics 的私有类，运行时用 NSClassFromString 取），同名
// 声明与运行时一致，只为了拿到正确的参数类型。不可用时 tachi_vdisplay_available 返回 0，
// 所有出口都不碰它们。POC 的口径（见 docs/2026-12-23-macos-computer-use-phase3-design.md）：
// maxPixels 必须是逻辑尺寸 × 倍率，否则系统给的是 1 倍屏；显式 release 后显示器随即消失。

@interface CGVirtualDisplayDescriptor : NSObject
@property (nonatomic) uint32_t vendorID;
@property (nonatomic) uint32_t productID;
@property (nonatomic) uint32_t serialNum;
@property (nonatomic, copy) NSString *name;
@property (nonatomic) CGSize sizeInMillimeters;
@property (nonatomic) uint32_t maxPixelsWide;
@property (nonatomic) uint32_t maxPixelsHigh;
@property (nonatomic) CGPoint redPrimary;
@property (nonatomic) CGPoint greenPrimary;
@property (nonatomic) CGPoint bluePrimary;
@property (nonatomic) CGPoint whitePoint;
@property (nonatomic, strong) dispatch_queue_t queue;
@end

@interface CGVirtualDisplayMode : NSObject
- (instancetype)initWithWidth:(uint32_t)width height:(uint32_t)height refreshRate:(double)refreshRate;
@end

@interface CGVirtualDisplaySettings : NSObject
@property (nonatomic) unsigned int hiDPI;
@property (nonatomic, copy) NSArray *modes;
@end

@interface CGVirtualDisplay : NSObject
- (instancetype)initWithDescriptor:(CGVirtualDisplayDescriptor *)descriptor;
- (int)applySettings:(CGVirtualDisplaySettings *)settings;
@property (nonatomic, readonly) uint32_t displayID;
@end

// 进程里同时只持有一块（上层另有单例检查）：g_vdisplay 非 NULL 时 start 直接返回它的 id。
// 队列是自有的串行队列、不依赖主线程 runloop，所以 go test 里也能用。
static CGVirtualDisplay *g_vdisplay = NULL;
static dispatch_queue_t g_vdqueue = NULL;

static int32_t tachi_vdisplay_available(void) {
    return NSClassFromString(@"CGVirtualDisplay") != NULL
        && NSClassFromString(@"CGVirtualDisplayDescriptor") != NULL
        && NSClassFromString(@"CGVirtualDisplayMode") != NULL
        && NSClassFromString(@"CGVirtualDisplaySettings") != NULL;
}

// tachi_vdisplay_start 建一块逻辑 width×height、缩放 scale 倍的显示器，返回 displayID（0 = 失败，
// 原因写进 errbuf）。创建后轮询等它出现在窗口服务器的显示器表里（最多 2s）。
static uint32_t tachi_vdisplay_start(uint32_t width, uint32_t height, uint32_t scale, char *errbuf, size_t errlen) {
    if (errbuf && errlen) errbuf[0] = 0;
    if (!tachi_vdisplay_available()) {
        if (errbuf) snprintf(errbuf, errlen, "CGVirtualDisplay is not available on this macOS");
        return 0;
    }
    if (g_vdisplay) return [g_vdisplay displayID];
    NSAutoreleasePool *pool = [[NSAutoreleasePool alloc] init];
    if (!g_vdqueue) g_vdqueue = dispatch_queue_create("tachi.virtualdisplay", NULL);

    CGVirtualDisplayDescriptor *desc = [[CGVirtualDisplayDescriptor alloc] init];
    desc.queue = g_vdqueue;
    desc.name = @"Tachi";
    desc.maxPixelsWide = width * (scale > 0 ? scale : 1);
    desc.maxPixelsHigh = height * (scale > 0 ? scale : 1);
    // 物理尺寸只是标称值（影响系统给的默认缩放与菜单栏大小），24 寸左右的手感。
    desc.sizeInMillimeters = CGSizeMake(600, 340);
    desc.productID = 0x1234;
    desc.vendorID = 0x3456;
    desc.serialNum = 1;
    desc.redPrimary = CGPointMake(0.68, 0.32);
    desc.greenPrimary = CGPointMake(0.265, 0.69);
    desc.bluePrimary = CGPointMake(0.15, 0.06);
    desc.whitePoint = CGPointMake(0.3127, 0.329);
    CGVirtualDisplay *vd = [[CGVirtualDisplay alloc] initWithDescriptor:desc];
    [desc release];
    if (!vd) {
        if (errbuf) snprintf(errbuf, errlen, "CGVirtualDisplay refused the descriptor");
        [pool drain];
        return 0;
    }
    usleep(150000);

    CGVirtualDisplaySettings *settings = [[CGVirtualDisplaySettings alloc] init];
    settings.hiDPI = scale > 1 ? 1 : 0;
    CGVirtualDisplayMode *mode = [[CGVirtualDisplayMode alloc] initWithWidth:width height:height refreshRate:60.0];
    settings.modes = @[mode];
    [mode release];
    int r = [vd applySettings:settings];
    [settings release];
    usleep(200000);

    uint32_t did = [vd displayID];
    int online = 0;
    for (int i = 0; i < 20 && did; i++) {
        uint32_t n = 0;
        CGDirectDisplayID ids[32];
        if (CGGetActiveDisplayList(32, ids, &n) == kCGErrorSuccess) {
            for (uint32_t k = 0; k < n; k++) {
                if (ids[k] == (CGDirectDisplayID)did) { online = 1; break; }
            }
        }
        if (online) break;
        usleep(100000);
    }
    if (!online) {
        if (errbuf) snprintf(errbuf, errlen, "virtual display did not come online (applySettings=%d displayID=%u)", r, did);
        [vd release];
        [pool drain];
        return 0;
    }
    g_vdisplay = vd; // 把 +1 的引用挂着，直到 stop
    [pool drain];
    return did;
}

// tachi_vdisplay_stop 释放持有的虚拟显示器，并等窗口服务器把它收走（最多 1s）——调用方通常
// 紧接着就要把窗口挪回原处。幂等。
static void tachi_vdisplay_stop(void) {
    if (!g_vdisplay) return;
    uint32_t did = [g_vdisplay displayID];
    [g_vdisplay release];
    g_vdisplay = NULL;
    for (int i = 0; i < 20 && did; i++) {
        uint32_t n = 0, k;
        CGDirectDisplayID ids[32];
        int still = 0;
        if (CGGetActiveDisplayList(32, ids, &n) == kCGErrorSuccess) {
            for (k = 0; k < n; k++) {
                if (ids[k] == (CGDirectDisplayID)did) { still = 1; break; }
            }
        }
        if (!still) break;
        usleep(50000);
    }
}

// tachi_vdisplay_alive 回答 displayID 现在还在不在窗口服务器的活跃显示器列表里。
static int32_t tachi_vdisplay_alive(uint32_t did) {
    if (!did) return 0;
    uint32_t n = 0;
    CGDirectDisplayID ids[32];
    if (CGGetActiveDisplayList(32, ids, &n) != kCGErrorSuccess) return 0;
    for (uint32_t i = 0; i < n; i++) {
        if (ids[i] == (CGDirectDisplayID)did) return 1;
    }
    return 0;
}

static void tachi_vdisplay_bounds(uint32_t did, double *x, double *y, double *w, double *h) {
    CGRect b = CGDisplayBounds((CGDirectDisplayID)did);
    if (x) *x = b.origin.x;
    if (y) *y = b.origin.y;
    if (w) *w = b.size.width;
    if (h) *h = b.size.height;
}

// tachi_window_frame_set 改 win 描述的那个 AXWindow 的位置和/或大小（屏幕点，左上原点）。
// 不激活应用、不动指针（AX 直接改 AXPosition / AXSize）。先改大小再改位置——窗口比目标屏
// 还大时先摆位置会被系统夹回（实测：标题栏被夹在菜单栏下，y 停在 30）。
// 返回 0 成功；1 没找到窗口；2 设置失败（AX 错误）；3 设置成功但窗口没落到位（应用夹住/
// 忽略，实际位置和大小写进 out 参数）。
static int32_t tachi_window_frame_set(int32_t pid, uint32_t winID, const char *title, double x, double y, double w, double h,
                                      int setPos, double nx, double ny, int setSize, double nw, double nh,
                                      double *outx, double *outy, double *outw, double *outh) {
    if (outx) *outx = 0;
    if (outy) *outy = 0;
    if (outw) *outw = 0;
    if (outh) *outh = 0;
    AXUIElementRef el = ax_best_window(pid, winID, title, x, y, w, h);
    if (!el) return 1;
    AXUIElementSetMessagingTimeout(el, 2.0);
    AXError e = kAXErrorSuccess;
    if (setSize) {
        CGSize sz = { nw, nh };
        AXValueRef v = AXValueCreate(kAXValueCGSizeType, &sz);
        if (!v) { CFRelease(el); return 2; }
        e = AXUIElementSetAttributeValue(el, kAXSizeAttribute, v);
        CFRelease(v);
        if (e != kAXErrorSuccess) { CFRelease(el); return 2; }
    }
    if (setPos) {
        CGPoint pt = { nx, ny };
        AXValueRef v = AXValueCreate(kAXValueCGPointType, &pt);
        if (!v) { CFRelease(el); return 2; }
        e = AXUIElementSetAttributeValue(el, kAXPositionAttribute, v);
        CFRelease(v);
        if (e != kAXErrorSuccess) { CFRelease(el); return 2; }
    }
    // 回读确认：有的应用会夹回来或干脆忽略，给 ~400ms 等它落位。
    CGPoint pt = {0, 0};
    CGSize sz = {0, 0};
    for (int i = 0; i < 10; i++) {
        if (ax_bounds(el, &pt, &sz)) {
            int okpos = !setPos || (fabs(pt.x - nx) <= 2 && fabs(pt.y - ny) <= 2);
            int oksz = !setSize || (fabs(sz.width - nw) <= 2 && fabs(sz.height - nh) <= 2);
            if (okpos && oksz) {
                if (outx) *outx = pt.x;
                if (outy) *outy = pt.y;
                if (outw) *outw = sz.width;
                if (outh) *outh = sz.height;
                CFRelease(el);
                return 0;
            }
        }
        usleep(40000);
    }
    if (outx) *outx = pt.x;
    if (outy) *outy = pt.y;
    if (outw) *outw = sz.width;
    if (outh) *outh = sz.height;
    CFRelease(el);
    return 3;
}

*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unsafe"
)

func nativeAvailable() bool { return true }

func nativeStatus() Permissions {
	var ax, screen C.int
	C.tachi_computer_status(&ax, &screen)
	return Permissions{Accessibility: ax != 0, ScreenCapture: screen != 0}
}

func nativeWindows() ([]Window, error) {
	p := C.tachi_computer_windows_json()
	if p == nil {
		return nil, errors.New("computer: window list came back empty")
	}
	defer C.tachi_computer_free(unsafe.Pointer(p))
	return decodeWindows(C.GoString(p))
}

// ── 快照与元素编号 ──────────────────────────────────────────────────────────

// windowRefs 是一个窗口最后一次快照里的元素句柄（ref → retained AXUIElementRef）。
type windowRefs struct {
	pid  int32
	refs map[string]unsafe.Pointer
}

var (
	refMu    sync.Mutex
	refStore = map[uint32]*windowRefs{}
)

func nativeSnapshot(win Window, opts TreeOptions) (*WindowTree, error) {
	if win.ID == 0 || win.PID <= 0 {
		return nil, errors.New("computer: invalid window")
	}
	o := opts.norm()
	var elems *unsafe.Pointer
	var n C.int
	p := C.tachi_computer_snapshot_json(C.int32_t(win.PID), C.int(o.MaxNodes), C.int(o.MaxDepth), &elems, &n)
	if p == nil {
		return nil, errors.New("computer: snapshot came back empty")
	}
	raw := C.GoString(p)
	C.tachi_computer_free(unsafe.Pointer(p))

	var handles []unsafe.Pointer
	if elems != nil && n > 0 {
		// 拷贝出来——数组本身马上要被 free，句柄（CFRetain 过的）归 Go 这边管。
		handles = append(handles, unsafe.Slice(elems, int(n))...)
	}
	if elems != nil {
		C.free(unsafe.Pointer(elems))
	}

	tree, err := decodeTree(raw, win.PID)
	if err != nil {
		releaseHandles(handles)
		return nil, err
	}
	if len(tree.Windows) == 0 {
		releaseHandles(handles)
		return nil, fmt.Errorf("no accessibility window for pid %d — the app exposes no window tree (it may have closed, or the permission is missing)", win.PID)
	}
	best := pickWindowTree(tree.Windows, win)

	// 按遍历顺序给的 e1..eN 换成了内容派生的稳定 ref（同一次快照内仍然指向同一个
	// 元素）；句柄数组还是按原来的顺序编号的，靠这份映射挂到新 ref 上。
	stable := stabilizeRefs(best.Root)
	keep := make(map[string]unsafe.Pointer, len(stable))
	for i, h := range handles {
		if ref, ok := stable[fmt.Sprintf("e%d", i+1)]; ok {
			keep[ref] = h
		} else {
			C.tachi_ax_release(h)
		}
	}

	refMu.Lock()
	if old := refStore[win.ID]; old != nil {
		for _, h := range old.refs {
			C.tachi_ax_release(h)
		}
		delete(refStore, win.ID)
	}
	if len(keep) > 0 {
		refStore[win.ID] = &windowRefs{pid: win.PID, refs: keep}
	}
	refMu.Unlock()
	return best, nil
}

func releaseHandles(hs []unsafe.Pointer) {
	for _, h := range hs {
		C.tachi_ax_release(h)
	}
}

// pickWindowTree 选出那个 window_id 对应的 AXWindow：优先按 CGWindowID 精确命中，
// 取不到时再按位置、大小、标题最接近的那个来配（窗口服务器与 AX 是同一个坐标空间）。
func pickWindowTree(wins []*WindowTree, win Window) *WindowTree {
	if len(wins) == 0 {
		return nil
	}
	if win.ID != 0 {
		for _, wt := range wins {
			if wt.WindowID == win.ID {
				return wt
			}
		}
	}
	best := wins[0]
	bestScore := treeScore(best, win)
	for _, wt := range wins[1:] {
		if s := treeScore(wt, win); s < bestScore {
			best, bestScore = wt, s
		}
	}
	return best
}

func treeScore(wt *WindowTree, win Window) float64 {
	score := 0.0
	if wt.Bounds != nil {
		score += math.Abs(wt.Bounds.X-win.X) + math.Abs(wt.Bounds.Y-win.Y) +
			math.Abs(wt.Bounds.Width-win.Width) + math.Abs(wt.Bounds.Height-win.Height)
	} else {
		score += 1e6
	}
	if wt.Title != win.Title {
		score += 500
	}
	return score
}

// lookupRefLocked 找出 windowID 最后快照里的一个 ref。调用方必须持着 refMu——
// 句柄在锁外拿着的风险是另一条快照把旧的都释放了。
func lookupRefLocked(windowID uint32, ref string) (unsafe.Pointer, error) {
	ws := refStore[windowID]
	if ws == nil {
		return nil, fmt.Errorf("no snapshot for window %d — call ComputerSnapshot first", windowID)
	}
	h := ws.refs[ref]
	if h == nil {
		return nil, fmt.Errorf("element %s is not in the last snapshot of window %d — call ComputerSnapshot again", ref, windowID)
	}
	return h, nil
}

func nativeRefCenter(windowID uint32, ref string) (float64, float64, error) {
	refMu.Lock()
	defer refMu.Unlock()
	h, err := lookupRefLocked(windowID, ref)
	if err != nil {
		return 0, 0, err
	}
	var cx, cy C.double
	if C.tachi_ax_center(h, &cx, &cy) != 0 {
		return 0, 0, fmt.Errorf("element %s has no usable bounds — it may be stale; call ComputerSnapshot again", ref)
	}
	return float64(cx), float64(cy), nil
}

func nativeRefHasAction(windowID uint32, ref, action string) bool {
	refMu.Lock()
	defer refMu.Unlock()
	h, err := lookupRefLocked(windowID, ref)
	if err != nil {
		return false
	}
	ca := C.CString(action)
	defer C.free(unsafe.Pointer(ca))
	return C.tachi_ax_has_action(h, ca) != 0
}

func nativePressRef(windowID uint32, ref string) error {
	refMu.Lock()
	defer refMu.Unlock()
	h, err := lookupRefLocked(windowID, ref)
	if err != nil {
		return err
	}
	if code := C.tachi_ax_press(h); code != 0 {
		return fmt.Errorf("AXPress on %s failed (AX error %d) — the element may be stale; call ComputerSnapshot again", ref, int(code))
	}
	return nil
}

func nativeSetRefValue(windowID uint32, ref, text string) error {
	refMu.Lock()
	defer refMu.Unlock()
	h, err := lookupRefLocked(windowID, ref)
	if err != nil {
		return err
	}
	ct := C.CString(text)
	defer C.free(unsafe.Pointer(ct))
	if code := C.tachi_ax_set_value(h, ct); code != 0 {
		return fmt.Errorf("setting the value of %s failed (AX error %d) — the element may be stale or not settable; call ComputerSnapshot again", ref, int(code))
	}
	return nil
}

// nativePressMenuItem presses a menu bar item of the app (see PressMenuItem).
func nativePressMenuItem(pid int32, path []string) error {
	if pid <= 0 {
		return errors.New("computer: invalid app")
	}
	if len(path) < 2 {
		return errors.New(`menu_path needs at least a menu bar title and an item title, e.g. ["File","Save"]`)
	}
	cpath := C.CString(strings.Join(path, "\x1f"))
	defer C.free(unsafe.Pointer(cpath))
	buf := make([]byte, 512)
	if code := C.tachi_ax_menu_press(C.int32_t(pid), cpath, (*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf))); code != 0 {
		msg := C.GoString((*C.char)(unsafe.Pointer(&buf[0])))
		if msg == "" {
			msg = "menu item not found"
		}
		return errors.New(msg)
	}
	return nil
}

// ── 合成输入 ────────────────────────────────────────────────────────────────

func nativeClickAt(x, y float64, button MouseButton, count int) error {
	if count < 1 {
		count = 1
	}
	if count > 2 {
		count = 2
	}
	b := C.int32_t(0)
	switch button {
	case ButtonRight:
		b = 1
	case ButtonMiddle:
		b = 2
	case ButtonLeft, "":
	default:
		return fmt.Errorf("unknown mouse button %q (want left, right or middle)", button)
	}
	if C.tachi_click_at(C.double(x), C.double(y), b, C.int32_t(count)) != 0 {
		return errors.New("posting the mouse click failed")
	}
	return nil
}

func nativeDrag(x1, y1, x2, y2 float64) error {
	if C.tachi_input_drag(C.double(x1), C.double(y1), C.double(x2), C.double(y2)) != 0 {
		return errors.New("posting the drag failed")
	}
	return nil
}

func nativeScroll(x, y float64, dx, dy int) error {
	if C.tachi_input_scroll(C.double(x), C.double(y), C.int32_t(dy), C.int32_t(dx)) != 0 {
		return errors.New("posting the scroll failed")
	}
	return nil
}

func nativePressKey(code uint16, flags uint64) error {
	if C.tachi_input_key(C.int32_t(code), C.uint64_t(flags)) != 0 {
		return errors.New("posting the key press failed")
	}
	return nil
}

func nativeTypeText(text string) error {
	ct := C.CString(text)
	defer C.free(unsafe.Pointer(ct))
	if C.tachi_input_type(ct) != 0 {
		return errors.New("posting the text input failed")
	}
	return nil
}

// nativePostText posts Unicode keyboard events straight to pid (background typing).
func nativePostText(pid int32, text string) error {
	ct := C.CString(text)
	defer C.free(unsafe.Pointer(ct))
	if C.tachi_input_post_type(C.int32_t(pid), ct) != 0 {
		return errors.New("posting the text to the process failed")
	}
	return nil
}

// nativePressElementAtPoint hit-tests win's application at (x, y), checks the hit belongs to
// win's own window (not another window of the same app covering it), and presses it through AXPress.
func nativePressElementAtPoint(win Window, x, y float64) (string, error) {
	if win.PID <= 0 {
		return "", errors.New("computer: invalid window")
	}
	ct := C.CString(win.Title)
	defer C.free(unsafe.Pointer(ct))
	var desc [200]C.char
	r := C.tachi_ax_press_at_point(C.int32_t(win.PID), C.double(x), C.double(y),
		C.uint32_t(win.ID), ct, C.double(win.X), C.double(win.Y), C.double(win.Width), C.double(win.Height),
		&desc[0], C.size_t(len(desc)))
	label := C.GoString(&desc[0])
	switch r {
	case 0:
		if label == "" {
			label = "the control"
		}
		return label, nil
	case 1:
		return "", fmt.Errorf("no accessibility element of %s at %.0f,%.0f", win.App, x, y)
	case 2:
		if label == "" {
			label = "the control"
		}
		return "", fmt.Errorf("the control at %.0f,%.0f (%s) has no AXPress action", x, y, label)
	case 3:
		return "", fmt.Errorf("AXPress on %s at %.0f,%.0f failed", label, x, y)
	case 4:
		other := label
		if other == "" {
			other = "another window"
		} else {
			other = fmt.Sprintf("%q", other)
		}
		return "", fmt.Errorf("the point %.0f,%.0f belongs to another window of %s (%s), not the target window — snapshot that window_id and target it instead",
			x, y, win.App, other)
	default:
		return "", fmt.Errorf("pressing at %.0f,%.0f failed (%d)", x, y, r)
	}
}

func nativeActivate(win Window) error {
	ct := C.CString(win.Title)
	defer C.free(unsafe.Pointer(ct))
	C.tachi_input_activate(C.int32_t(win.PID), C.uint32_t(win.ID), ct,
		C.double(win.X), C.double(win.Y), C.double(win.Width), C.double(win.Height))
	return nil
}

// nativeSetWindowFrame 改窗口的位置和/或大小（AX 属性，不激活应用、不动指针）。
func nativeSetWindowFrame(win Window, setPos bool, x, y float64, setSize bool, w, h float64) error {
	if win.ID == 0 || win.PID <= 0 {
		return errors.New("computer: invalid window")
	}
	ct := C.CString(win.Title)
	defer C.free(unsafe.Pointer(ct))
	pos, size := C.int(0), C.int(0)
	if setPos {
		pos = 1
	}
	if setSize {
		size = 1
	}
	var gotx, goty, gotw, goth C.double
	r := C.tachi_window_frame_set(C.int32_t(win.PID), C.uint32_t(win.ID), ct,
		C.double(win.X), C.double(win.Y), C.double(win.Width), C.double(win.Height),
		pos, C.double(x), C.double(y), size, C.double(w), C.double(h),
		&gotx, &goty, &gotw, &goth)
	what := "frame"
	switch {
	case setPos && setSize:
		what = "position and size"
	case setPos:
		what = "position"
	case setSize:
		what = "size"
	}
	switch r {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("no accessibility window matches %q in pid %d — it may have closed", win.Title, win.PID)
	case 2:
		return fmt.Errorf("the app refused to change the window's %s", what)
	case 3:
		return fmt.Errorf("the window's %s change did not take effect — it is now at %.0f,%.0f %.0fx%.0f (the app may clamp, resize or ignore frame changes)",
			what, float64(gotx), float64(goty), float64(gotw), float64(goth))
	default:
		return fmt.Errorf("changing the window's %s failed (%d)", what, r)
	}
}

func nativeVirtualDisplayAvailable() bool { return C.tachi_vdisplay_available() != 0 }

func nativeVirtualDisplayStart(width, height, scale int) (uint32, error) {
	var errbuf [256]C.char
	id := C.tachi_vdisplay_start(C.uint32_t(width), C.uint32_t(height), C.uint32_t(scale),
		&errbuf[0], C.size_t(len(errbuf)))
	if id == 0 {
		msg := C.GoString(&errbuf[0])
		if msg == "" {
			msg = "could not create a virtual display"
		}
		return 0, errors.New(msg)
	}
	return uint32(id), nil
}

func nativeVirtualDisplayStop() { C.tachi_vdisplay_stop() }

func nativeVirtualDisplayAlive(id uint32) bool { return C.tachi_vdisplay_alive(C.uint32_t(id)) != 0 }

func nativeVirtualDisplayBounds(id uint32) Bounds {
	var x, y, w, h C.double
	C.tachi_vdisplay_bounds(C.uint32_t(id), &x, &y, &w, &h)
	return Bounds{X: float64(x), Y: float64(y), Width: float64(w), Height: float64(h)}
}

func nativeFrontmostPID() int32 {
	return int32(C.tachi_frontmost_pid())
}

func nativeFocusedWindowMatches(win Window) bool {
	ct := C.CString(win.Title)
	defer C.free(unsafe.Pointer(ct))
	return C.tachi_focused_window_matches(C.int32_t(win.PID), C.uint32_t(win.ID), ct,
		C.double(win.X), C.double(win.Y), C.double(win.Width), C.double(win.Height)) != 0
}

func nativeTitlesCompat(axTitle, wantTitle string) bool {
	ca := C.CString(axTitle)
	defer C.free(unsafe.Pointer(ca))
	cb := C.CString(wantTitle)
	defer C.free(unsafe.Pointer(cb))
	return C.tachi_titles_compat_utf8(ca, cb) != 0
}

func nativeWatchStart() bool { return C.tachi_watch_start() == 0 }
func nativeWatchRun()        { C.tachi_watch_run() }
func nativeWatchStop()       { C.tachi_watch_stop() }
func nativeWatchTake() (string, bool) {
	var buf [256]C.char
	if C.tachi_watch_take(&buf[0], C.size_t(len(buf))) == 0 {
		return "", false
	}
	return C.GoString(&buf[0]), true
}
func nativeWatchReanchor()   { C.tachi_watch_reanchor() }

// PasteText inserts text through the clipboard: save every clipboard item → set the text →
// Cmd+V → wait until the focused element's value shows the text (or a conservative 450ms when
// the app exposes no readable focused value) → restore the clipboard. It is the `paste`
// action's path — for Electron/Chromium apps whose text fields ignore Unicode key events.
func PasteText(text string) error {
	if text == "" {
		return nil
	}
	snap := C.tachi_clipboard_save()
	ct := C.CString(text)
	defer C.free(unsafe.Pointer(ct))
	C.tachi_clipboard_set_text(ct)
	keyErr := nativePressKey(9, 1<<20) // V with Cmd
	if keyErr == nil {
		deadline := time.Now().Add(1500 * time.Millisecond)
		for {
			r := int(C.tachi_ax_focused_contains(ct))
			if r == 1 {
				break
			}
			if r < 0 {
				time.Sleep(450 * time.Millisecond)
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)
	}
	C.tachi_clipboard_restore(snap)
	return keyErr
}

// nativeWindowFingerprint reads the window's accessibility tree without assigning refs and
// returns a hash of it — for polling whether the UI changed / has settled after an action.
func nativeWindowFingerprint(win Window) (uint64, error) {
	if win.ID == 0 || win.PID <= 0 {
		return 0, errors.New("computer: invalid window")
	}
	const nodes, depth = 250, 10
	var n C.int
	p := C.tachi_computer_snapshot_json(C.int32_t(win.PID), C.int(nodes), C.int(depth), nil, &n)
	if p == nil {
		return 0, errors.New("computer: fingerprint came back empty")
	}
	raw := C.GoString(p)
	C.tachi_computer_free(unsafe.Pointer(p))
	h := uint64(14695981039346656037)
	for i := 0; i < len(raw); i++ {
		h ^= uint64(raw[i])
		h *= 1099511628211
	}
	return h, nil
}
