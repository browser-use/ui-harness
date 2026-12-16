#import <AppKit/AppKit.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import "native.h"
#include <math.h>
#include <unistd.h>

static NSMutableArray *elements;
static NSMutableDictionary<NSNumber *, NSArray *> *appElements;

static char *json(id object) {
    NSData *data = [NSJSONSerialization dataWithJSONObject:object options:0 error:NULL];
    NSString *text = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
    return strdup(text.UTF8String ?: "{}");
}

char *cu_permissions(int request) {
    @autoreleasepool {
        NSDictionary *options = @{(__bridge NSString *)kAXTrustedCheckOptionPrompt: @(request != 0)};
        BOOL ax = AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)options);
        BOOL screen = CGPreflightScreenCaptureAccess();
        if (request && !screen) screen = CGRequestScreenCaptureAccess();
        return json(@{@"accessibility": @(ax), @"screen_recording": @(screen)});
    }
}

char *cu_windows(int offset, int limit, int includeAuxiliary) {
    @autoreleasepool {
        NSArray *info = CFBridgingRelease(CGWindowListCopyWindowInfo(
            kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID));
        NSMutableArray *page = [NSMutableArray array];
        NSInteger total = 0;
        for (NSDictionary *window in info) {
            if (!includeAuxiliary && [window[(__bridge NSString *)kCGWindowLayer] intValue] != 0) continue;
            NSNumber *pid = window[(__bridge NSString *)kCGWindowOwnerPID];
            if (pid.intValue == getpid()) continue; // the agent cursor overlay
            NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid.intValue];
            if (!app || (app.activationPolicy != NSApplicationActivationPolicyRegular &&
                         (!includeAuxiliary || !app.bundleIdentifier.length))) continue;
            if (total++ < offset || page.count >= (NSUInteger)limit) continue;
            [page addObject:@{
                @"id": window[(__bridge NSString *)kCGWindowNumber],
                @"pid": pid,
                @"app": app.localizedName ?: @"",
                @"bundle_id": app.bundleIdentifier ?: @"",
                @"title": window[(__bridge NSString *)kCGWindowName] ?: @"",
                @"bounds": window[(__bridge NSString *)kCGWindowBounds] ?: @{}
            }];
        }
        return json(@{@"windows": page, @"offset": @(offset), @"page_size": @(limit), @"total": @(total)});
    }
}

char *cu_app_window(int pid, uint32_t windowID, const char *title) {
    @autoreleasepool {
        NSArray *info = CFBridgingRelease(CGWindowListCopyWindowInfo(
            kCGWindowListExcludeDesktopElements, kCGNullWindowID));
        NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
        if (!app) return NULL;
        NSString *preferred = @(title);
        NSDictionary *fallback = nil;
        for (NSDictionary *window in info) {
            if ([window[(__bridge NSString *)kCGWindowOwnerPID] intValue] != pid) continue;
            NSNumber *number = window[(__bridge NSString *)kCGWindowNumber];
            if (!number || (windowID != 0 && number.unsignedIntValue != windowID)) continue;
            NSString *name = window[(__bridge NSString *)kCGWindowName] ?: @"";
            BOOL matchesTitle = preferred.length != 0 && [name isEqual:preferred];
            if ([window[(__bridge NSString *)kCGWindowLayer] intValue] != 0 && !matchesTitle && windowID == 0) continue;
            NSDictionary *bounds = window[(__bridge NSString *)kCGWindowBounds] ?: @{};
            if ([bounds[@"Width"] doubleValue] <= 0 || [bounds[@"Height"] doubleValue] <= 0) continue;
            NSDictionary *candidate = @{
                @"id": number, @"pid": @(pid), @"app": app.localizedName ?: @"",
                @"bundle_id": app.bundleIdentifier ?: @"", @"title": name, @"bounds": bounds
            };
            if (windowID != 0 || matchesTitle) return json(candidate);
            if (!fallback) fallback = candidate;
        }
        return fallback ? json(fallback) : NULL;
    }
}

static id attribute(AXUIElementRef element, CFStringRef key) {
    CFTypeRef value = NULL;
    if (AXUIElementCopyAttributeValue(element, key, &value) != kAXErrorSuccess) return nil;
    return CFBridgingRelease(value);
}

static void addText(NSMutableDictionary *node, NSString *key, id value) {
    if ([value isKindOfClass:NSNumber.class]) value = [value stringValue];
    if (![value isKindOfClass:NSString.class] || [value length] == 0) return;
    NSString *text = value;
    if (text.length > 1600) text = [text substringWithRange:[text rangeOfComposedCharacterSequencesForRange:NSMakeRange(0, 1600)]];
    node[key] = text;
}

static void visit(id object, int depth, int limit, NSMutableArray *nodes, BOOL *truncated, NSTimeInterval deadline) {
    if (nodes.count >= (NSUInteger)limit || NSProcessInfo.processInfo.systemUptime >= deadline) {
        *truncated = YES;
        return;
    }
    AXUIElementRef element = (__bridge AXUIElementRef)object;
    if (CFGetTypeID(element) != AXUIElementGetTypeID()) return;
    NSNumber *index = @(elements.count);
    [elements addObject:object];
    NSMutableDictionary *node = [@{@"element": index, @"depth": @(depth)} mutableCopy];
    [nodes addObject:node];
    id role = attribute(element, kAXRoleAttribute);
    id subrole = attribute(element, kAXSubroleAttribute);
    addText(node, @"role", role);
    addText(node, @"subrole", subrole);
    if (![subrole isEqual:@"AXSecureTextField"] && ![role isEqual:@"AXSecureTextField"]) {
        addText(node, @"title", attribute(element, kAXTitleAttribute));
        addText(node, @"description", attribute(element, kAXDescriptionAttribute));
        addText(node, @"value", attribute(element, kAXValueAttribute));
        addText(node, @"selected_text", attribute(element, kAXSelectedTextAttribute));
    } else {
        // A secure field reports only filled or empty, and an unreadable field reports empty.
        id value = attribute(element, kAXValueAttribute);
        BOOL filled = [attribute(element, kAXNumberOfCharactersAttribute) integerValue] > 0 ||
                      ([value isKindOfClass:NSString.class] && [value length] > 0);
        node[@"filled"] = filled ? @YES : @NO;
    }
    if ([attribute(element, kAXEnabledAttribute) isEqual:@NO]) node[@"disabled"] = @YES;
    if ([attribute(element, kAXFocusedAttribute) isEqual:@YES]) node[@"focused"] = @YES;
    CFArrayRef actions = NULL;
    if (AXUIElementCopyActionNames(element, &actions) == kAXErrorSuccess && actions)
        node[@"actions"] = CFBridgingRelease(actions);

    id children = attribute(element, kAXChildrenAttribute);
    if (![children isKindOfClass:NSArray.class]) return;
    if (depth == 0) {
        if ([children count] > 0) *truncated = YES;
        return;
    }
    for (id child in children) {
        if (nodes.count >= (NSUInteger)limit || NSProcessInfo.processInfo.systemUptime >= deadline) {
            *truncated = YES;
            break;
        }
        visit(child, depth - 1, limit, nodes, truncated, deadline);
    }
}

char *cu_inspect(int pid, int depth, int limit) {
    @autoreleasepool {
        elements = [NSMutableArray array];
        AXUIElementRef app = AXUIElementCreateApplication(pid);
        AXUIElementSetMessagingTimeout(app, 0.35f);
        id window = attribute(app, kAXFocusedWindowAttribute) ?: attribute(app, kAXMainWindowAttribute);
        CFRelease(app);
        if (!window) return NULL;
        NSMutableArray *nodes = [NSMutableArray array];
        BOOL truncated = NO;
        visit(window, depth, limit, nodes, &truncated, NSProcessInfo.processInfo.systemUptime + 3);
        for (NSMutableDictionary *node in nodes) node[@"depth"] = @(depth - [node[@"depth"] intValue]);
        if (!appElements) appElements = [NSMutableDictionary dictionary];
        if (appElements.count >= 32 && !appElements[@(pid)]) [appElements removeAllObjects];
        appElements[@(pid)] = elements;
        return json(@{@"pid": @(pid), @"elements": nodes, @"truncated": @(truncated)});
    }
}

int cu_focus(int pid, bool allowAccessory) {
    @autoreleasepool {
        NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
        if (!app) return 0;
        if (app.active) return 1;
        // Accessory apps, such as Apple's password panels, take pointer input without becoming frontmost.
        if (allowAccessory && app.activationPolicy != NSApplicationActivationPolicyRegular) return 1;
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        [app activateWithOptions:NSApplicationActivateIgnoringOtherApps];
#pragma clang diagnostic pop
        // Wait for WindowServer to finish the activation before sending global input.
        AXUIElementRef target = AXUIElementCreateApplication(pid);
        AXUIElementSetMessagingTimeout(target, 0.25f);
        id window = attribute(target, kAXFocusedWindowAttribute) ?: attribute(target, kAXMainWindowAttribute);
        CFRelease(target);
        if (window) AXUIElementPerformAction((__bridge AXUIElementRef)window, kAXRaiseAction);
        for (int i = 0; i < 50; i++) {
            if ([NSWorkspace sharedWorkspace].frontmostApplication.processIdentifier == pid) return 1;
            usleep(20000);
        }
        return 0;
    }
}

int cu_press(int index) {
    @autoreleasepool {
        if (index < 0 || (NSUInteger)index >= elements.count) return kAXErrorIllegalArgument;
        return AXUIElementPerformAction((__bridge AXUIElementRef)elements[index], kAXPressAction);
    }
}

static int pair(CGEventRef down, CGEventRef up, int pid, uint32_t milliseconds) {
    if (!down || !up) {
        if (down) CFRelease(down);
        if (up) CFRelease(up);
        return 0;
    }
    if (pid > 0) {
        CGEventPostToPid(pid, down);
        if (milliseconds) usleep(milliseconds * 1000);
        CGEventPostToPid(pid, up);
    } else {
        CGEventPost(kCGHIDEventTap, down);
        if (milliseconds) usleep(milliseconds * 1000);
        CGEventPost(kCGHIDEventTap, up);
    }
    CFRelease(down);
    CFRelease(up);
    return 1;
}

// Mouse events posted at the HID tap move the user's real pointer to the
// target. Actions save where it was and put it back afterwards, unless the
// user has moved it themselves in the meantime, so agent clicks, drags and
// scrolls do not steal the pointer from wherever the user parked it. A user
// move between two posted events would be masked by the next event warping
// the pointer back to the target, so multi-event actions check between
// events (pointerAt) and remember it; the final check alone cannot tell.
static CGPoint pointerLocation(void) {
    CGEventRef event = CGEventCreate(NULL);
    CGPoint point = event ? CGEventGetLocation(event) : CGPointZero;
    if (event) CFRelease(event);
    return point;
}

static BOOL nearPoint(CGPoint a, CGPoint b) {
    return fabs(a.x - b.x) <= 1 && fabs(a.y - b.y) <= 1;
}

// pointerAt reports whether the pointer is where the last posted event left
// it, waiting briefly for that event to take effect: CGEventPost is
// asynchronous, so an immediate read can still show the old position. The
// wait only runs while the pointer is somewhere unexpected, and callers stop
// checking once the user has moved it, so it costs at most 20ms per action.
static BOOL pointerAt(CGPoint expected) {
    for (int i = 0;; i++) {
        if (nearPoint(pointerLocation(), expected)) return YES;
        if (i == 20) return NO;
        usleep(1000);
    }
}

static void restorePointer(CGPoint saved, CGPoint leftAt, BOOL userMoved) {
    if (userMoved || nearPoint(saved, leftAt)) return;
    // The final event may not have landed yet, leaving the pointer still at
    // saved; wait for it as in pointerAt, but bail out at once if the user
    // has taken the pointer somewhere else, and give up if it never moves
    // (the action did not relocate it, so there is nothing to restore).
    for (int i = 0;; i++) {
        CGPoint now = pointerLocation();
        if (nearPoint(now, leftAt)) break;
        if (!nearPoint(now, saved) || i == 20) return;
        usleep(1000);
    }
    CGWarpMouseCursorPosition(saved);
    // Deliberately no CGAssociateMouseAndMouseCursorPosition(true): warping
    // does not dissociate the mouse and cursor, there is no API to read the
    // prior association state, and forcing it would break an app that
    // intentionally dissociated them (e.g. pointer lock).
}

static BOOL pointBelongsToProcess(int pid, double x, double y) {
    AXUIElementRef system = AXUIElementCreateSystemWide();
    AXUIElementRef element = NULL;
    AXError result = AXUIElementCopyElementAtPosition(system, x, y, &element);
    CFRelease(system);
    if (result != kAXErrorSuccess || !element) return NO;
    pid_t actual = 0;
    BOOL matches = AXUIElementGetPid(element, &actual) == kAXErrorSuccess && actual == pid;
    CFRelease(element);
    return matches;
}

static BOOL pointHitsWindow(int pid, uint32_t windowID, CGPoint point) {
    @autoreleasepool {
        NSArray *windows = CFBridgingRelease(CGWindowListCopyWindowInfo(
            kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID));
        // The list is front to back. Refuse a different window of the same process on top.
        for (NSDictionary *window in windows) {
            if ([window[(__bridge NSString *)kCGWindowOwnerPID] intValue] != pid) continue;
            NSDictionary *bounds = window[(__bridge NSString *)kCGWindowBounds];
            CGRect rect;
            if (bounds && CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)bounds, &rect) &&
                CGRectContainsPoint(rect, point)) {
                return [window[(__bridge NSString *)kCGWindowNumber] unsignedIntValue] == windowID;
            }
        }
        return NO;
    }
}

int cu_options_click(int pid, uint32_t windowID, double x, double y, int button, int count, uint64_t flags, uint32_t milliseconds) {
    CGPoint point = CGPointMake(x, y);
    if (windowID && !pointHitsWindow(pid, windowID, point)) return -2;
    if (!pointBelongsToProcess(pid, x, y)) return -1;
    CGMouseButton mouse = button == 2 ? kCGMouseButtonCenter : (button == 1 ? kCGMouseButtonRight : kCGMouseButtonLeft);
    CGEventType downType = button == 2 ? kCGEventOtherMouseDown : (button == 1 ? kCGEventRightMouseDown : kCGEventLeftMouseDown);
    CGEventType upType = button == 2 ? kCGEventOtherMouseUp : (button == 1 ? kCGEventRightMouseUp : kCGEventLeftMouseUp);
    CGPoint saved = pointerLocation();
    BOOL userMoved = NO;
    for (int i = 1; i <= count; i++) {
        CGEventRef down = CGEventCreateMouseEvent(NULL, downType, point, mouse);
        CGEventRef up = CGEventCreateMouseEvent(NULL, upType, point, mouse);
        if (down) CGEventSetIntegerValueField(down, kCGMouseEventClickState, i);
        if (up) CGEventSetIntegerValueField(up, kCGMouseEventClickState, i);
        if (down) CGEventSetFlags(down, flags);
        if (up) CGEventSetFlags(up, flags);
        if (!down || !up) {
            if (down) CFRelease(down);
            if (up) CFRelease(up);
            restorePointer(saved, point, userMoved);
            return 0;
        }
        CGEventPost(kCGHIDEventTap, down);
        CFRelease(down);
        if (milliseconds) {
            usleep(milliseconds * 1000);
            if (!userMoved && !pointerAt(point)) userMoved = YES;
        }
        CGEventPost(kCGHIDEventTap, up);
        CFRelease(up);
        if (i < count) {
            usleep(40000);
            if (!userMoved && !pointerAt(point)) userMoved = YES;
        }
    }
    restorePointer(saved, point, userMoved);
    return 1;
}

int cu_click(int pid, double x, double y, int button, int count) {
    return cu_options_click(pid, 0, x, y, button, count, 0, 0);
}

int cu_scroll_units(int pid, double x, double y, int dx, int dy, int pixels) {
    if (!pointBelongsToProcess(pid, x, y)) return -1;
    CGEventRef event = CGEventCreateScrollWheelEvent(NULL, pixels ? kCGScrollEventUnitPixel : kCGScrollEventUnitLine, 2, dy, dx);
    if (!event) return 0;
    CGPoint saved = pointerLocation();
    CGEventSetLocation(event, CGPointMake(x, y));
    CGEventPost(kCGHIDEventTap, event);
    CFRelease(event);
    restorePointer(saved, CGPointMake(x, y), NO);
    return 1;
}

int cu_scroll(int pid, double x, double y, int dx, int dy) {
    return cu_scroll_units(pid, x, y, dx, dy, 0);
}

int cu_drag(int pid, double x, double y, double endX, double endY) {
    if (!pointBelongsToProcess(pid, x, y) || !pointBelongsToProcess(pid, endX, endY)) return -1;
    CGPoint from = CGPointMake(x, y);
    CGPoint to = CGPointMake(endX, endY);
    CGEventType types[] = {kCGEventLeftMouseDown, kCGEventLeftMouseDragged,
                           kCGEventLeftMouseDragged, kCGEventLeftMouseUp};
    CGPoint points[] = {from, from, to, to};
    CGEventRef events[4] = {0};
    for (int i = 0; i < 4; i++) {
        events[i] = CGEventCreateMouseEvent(NULL, types[i], points[i], kCGMouseButtonLeft);
        if (!events[i]) {
            for (int j = 0; j < i; j++) CFRelease(events[j]);
            return 0;
        }
    }
    CGPoint saved = pointerLocation();
    BOOL userMoved = NO;
    for (int i = 0; i < 4; i++) {
        if (i > 0 && !userMoved && !pointerAt(points[i - 1])) userMoved = YES;
        CGEventPost(kCGHIDEventTap, events[i]);
        CFRelease(events[i]);
        if (i < 3) usleep(20000);
    }
    restorePointer(saved, to, userMoved);
    return 1;
}

// cu_drag_glide drags like cu_drag while the agent cursor slides from start to end, posting the drag along the
// cursor's own timing so the item moves with it and drops as it arrives.
int cu_drag_glide(int pid, double x, double y, double endX, double endY) {
    if (!pointBelongsToProcess(pid, x, y) || !pointBelongsToProcess(pid, endX, endY)) return -1;
    CGPoint saved = pointerLocation();
    BOOL userMoved = NO;
    CGPoint leftAt = CGPointMake(x, y);
    CGEventRef down = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseDown, leftAt, kCGMouseButtonLeft);
    if (!down) return 0;
    CGEventPost(kCGHIDEventTap, down);
    CFRelease(down);
    cu_cursor_slide(endX, endY);
    for (int frame = 1;; frame++) {
        usleep(16667);
        if (!userMoved && !pointerAt(leftAt)) userMoved = YES;
        double p = cu_cursor_progress(frame / 60.0);
        CGPoint next = CGPointMake(x + (endX - x) * p, y + (endY - y) * p);
        CGEventRef drag = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseDragged, next, kCGMouseButtonLeft);
        if (drag) {
            CGEventPost(kCGHIDEventTap, drag);
            CFRelease(drag);
            leftAt = next;
        }
        if (p >= 1) break;
    }
    usleep(20000);
    if (!userMoved && !pointerAt(leftAt)) userMoved = YES;
    CGEventRef up = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseUp, CGPointMake(endX, endY), kCGMouseButtonLeft);
    if (!up) {
        restorePointer(saved, leftAt, userMoved);
        return 0;
    }
    CGEventPost(kCGHIDEventTap, up);
    CFRelease(up);
    restorePointer(saved, CGPointMake(endX, endY), userMoved);
    return 1;
}

int cu_options_key(int pid, int code, uint64_t flags, uint32_t milliseconds) {
    CGEventRef down = CGEventCreateKeyboardEvent(NULL, code, true);
    CGEventRef up = CGEventCreateKeyboardEvent(NULL, code, false);
    if (down) CGEventSetFlags(down, flags);
    if (up) CGEventSetFlags(up, flags);
    return pair(down, up, pid, milliseconds);
}

// cu_hid_key posts a chord at the HID level with each modifier key held around it, as a keyboard would,
// so system-wide hot keys (Carbon RegisterEventHotKey) see it; events posted to a process never reach them.
int cu_hid_key(int code, uint64_t flags, uint32_t milliseconds) {
    static const struct { uint64_t flag; CGKeyCode code; } held[] = {
        {kCGEventFlagMaskControl, 59}, {kCGEventFlagMaskAlternate, 58}, {kCGEventFlagMaskShift, 56}, {kCGEventFlagMaskCommand, 55}};
    enum { count = sizeof held / sizeof held[0] };
    CGEventRef events[2 * count + 2];
    int n = 0;
    uint64_t state = 0;
    for (int i = 0; i < count; i++) {
        if (!(flags & held[i].flag)) continue;
        state |= held[i].flag;
        events[n] = CGEventCreateKeyboardEvent(NULL, held[i].code, true);
        if (events[n]) CGEventSetFlags(events[n], state);
        n++;
    }
    int keyDown = n;
    for (int down = 1; down >= 0; down--) {
        events[n] = CGEventCreateKeyboardEvent(NULL, code, down);
        if (events[n]) CGEventSetFlags(events[n], flags);
        n++;
    }
    for (int i = count - 1; i >= 0; i--) {
        if (!(flags & held[i].flag)) continue;
        state &= ~held[i].flag;
        events[n] = CGEventCreateKeyboardEvent(NULL, held[i].code, false);
        if (events[n]) CGEventSetFlags(events[n], state);
        n++;
    }
    BOOL complete = YES;
    for (int i = 0; i < n; i++) complete = complete && events[i];
    for (int i = 0; i < n; i++) {
        if (complete) {
            CGEventPost(kCGHIDEventTap, events[i]);
            usleep(i == keyDown && milliseconds ? milliseconds * 1000 : 10000);
        }
        if (events[i]) CFRelease(events[i]);
    }
    return complete;
}

int cu_key(int pid, int code, uint64_t flags) {
    return cu_options_key(pid, code, flags, 0);
}

static BOOL secureText(AXUIElementRef element);

// stillFocused reports whether pid is frontmost with field still focused, and no other element holds the system-wide focus.
static BOOL stillFocused(int pid, id field) {
    if (NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier != pid) return NO;
    AXUIElementRef app = AXUIElementCreateApplication(pid);
    id now = attribute(app, kAXFocusedUIElementAttribute);
    CFRelease(app);
    if (!now || !CFEqual((__bridge CFTypeRef)now, (__bridge CFTypeRef)field)) return NO;
    AXUIElementRef system = AXUIElementCreateSystemWide();
    id global = attribute(system, kAXFocusedUIElementAttribute);
    CFRelease(system);
    // A secure prompt may hide the system-wide focus from accessibility; when it is readable it must be the same field.
    return !global || CFEqual((__bridge CFTypeRef)global, (__bridge CFTypeRef)field);
}

int cu_type(int pid, const uint16_t *text, int count) {
    // A focused secure field ignores events posted to its process, so type at the HID level as a keyboard does.
    AXUIElementRef app = AXUIElementCreateApplication(pid);
    id focused = attribute(app, kAXFocusedUIElementAttribute);
    CFRelease(app);
    int target = focused && secureText((__bridge AXUIElementRef)focused) ? 0 : pid;
    // HID events follow the keyboard focus, so a newline or tab could move the rest of a secret out of the field.
    for (int i = 0; target == 0 && i < count; i++)
        if (text[i] == '\n' || text[i] == '\t') return 0;
    for (int i = 0; i < count; i++) {
        uint16_t unit = text[i];
        if (target == 0 && !stillFocused(pid, focused)) return 0;
        if (unit == '\n' || unit == '\t') {
            if (!cu_key(pid, unit == '\n' ? 36 : 48, 0)) return 0;
            continue;
        }
        int length = (unit >= 0xD800 && unit <= 0xDBFF && i + 1 < count) ? 2 : 1;
        CGEventRef down = CGEventCreateKeyboardEvent(NULL, 0, true);
        CGEventRef up = CGEventCreateKeyboardEvent(NULL, 0, false);
        if (down) CGEventKeyboardSetUnicodeString(down, length, text + i);
        if (up) CGEventKeyboardSetUnicodeString(up, length, text + i);
        if (!pair(down, up, target, 0)) return 0;
        i += length - 1;
    }
    return 1;
}

static NSError *captureError(NSString *message) {
    return [NSError errorWithDomain:@"CodexMacTools" code:1 userInfo:@{NSLocalizedDescriptionKey: message}];
}

// Picks what to capture from the shareable content, or says why it can't.
typedef SCContentFilter *(^CaptureChoice)(SCShareableContent *content, NSString * __autoreleasing *why);

// capture takes one image through ScreenCaptureKit: a window as a PNG at its full size, the screen as a JPEG at most
// maxScreenWidth pixels wide, since a detailed full-screen PNG can pass the 8 MiB limit.
static const size_t maxScreenWidth = 2560;

static unsigned char *capture(const char *what, BOOL window, CaptureChoice choose, size_t *length, char **failure) {
    @autoreleasepool {
        // A fresh MCP helper can receive capture before any window query has initialized CoreGraphics.
        CFArrayRef windows = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly, kCGNullWindowID);
        if (windows) CFRelease(windows);
        if (!CGPreflightScreenCaptureAccess()) {
            *failure = strdup("macOS Screen Recording is required; call permissions with request=true or grant it in System Settings");
            return NULL;
        }
        if (@available(macOS 14.0, *)) {
            dispatch_semaphore_t done = dispatch_semaphore_create(0);
            __block NSError *problem = nil;
            __block NSData *png = nil;
            [SCShareableContent getShareableContentExcludingDesktopWindows:YES
                                                                onScreenWindowsOnly:NO
                                                                    completionHandler:^(SCShareableContent *content, NSError *error) {
                if (error) {
                    problem = error;
                    dispatch_semaphore_signal(done);
                    return;
                }
                NSString *why = nil;
                SCContentFilter *filter = choose(content, &why);
                if (!filter) {
                    problem = captureError(why);
                    dispatch_semaphore_signal(done);
                    return;
                }
                SCStreamConfiguration *config = [[SCStreamConfiguration alloc] init];
                CGFloat scale = filter.pointPixelScale;
                size_t width = MAX(1, round(filter.contentRect.size.width * scale));
                size_t height = MAX(1, round(filter.contentRect.size.height * scale));
                if (!window && width > maxScreenWidth) {
                    height = MAX(1, round((double)height * maxScreenWidth / width));
                    width = maxScreenWidth;
                }
                config.width = width;
                config.height = height;
                config.showsCursor = NO;
                config.ignoreShadowsSingleWindow = window;
                if ((double)config.width * config.height > 24000000) {
                    problem = captureError(@"window exceeds 24 megapixels; resize it and retry");
                    dispatch_semaphore_signal(done);
                    return;
                }
                [SCScreenshotManager captureImageWithFilter:filter configuration:config
                                          completionHandler:^(CGImageRef image, NSError *captureFailure) {
                    if (image) {
                        NSBitmapImageRep *bitmap = [[NSBitmapImageRep alloc] initWithCGImage:image];
                        png = window ? [bitmap representationUsingType:NSBitmapImageFileTypePNG properties:@{}]
                                     : [bitmap representationUsingType:NSBitmapImageFileTypeJPEG
                                                            properties:@{NSImageCompressionFactor: @0.85}];
                    }
                    if (!png) problem = captureFailure ?: captureError([NSString stringWithFormat:@"%s screenshot failed", what]);
                    dispatch_semaphore_signal(done);
                }];
            }];
            if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 10 * NSEC_PER_SEC))) {
                *failure = strdup([NSString stringWithFormat:@"%s screenshot timed out", what].UTF8String);
                return NULL;
            }
            if (!png || png.length > 8 * 1024 * 1024) {
                NSString *tooLarge = window ? @"captured PNG exceeds 8 MiB; resize the window and retry"
                                            : @"captured screen image exceeds 8 MiB";
                *failure = strdup((problem.localizedDescription ?: tooLarge).UTF8String);
                return NULL;
            }
            unsigned char *buffer = malloc(png.length);
            if (!buffer) {
                *failure = strdup("could not allocate screenshot buffer");
                return NULL;
            }
            memcpy(buffer, png.bytes, png.length);
            *length = png.length;
            return buffer;
        }
        *failure = strdup("screenshots require macOS 14 or later");
        return NULL;
    }
}

unsigned char *cu_capture(uint32_t windowID, size_t *length, char **failure) {
    return capture("window", YES, ^SCContentFilter *(SCShareableContent *content, NSString * __autoreleasing *why) {
        for (SCWindow *window in content.windows) {
            if (window.windowID == windowID) return [[SCContentFilter alloc] initWithDesktopIndependentWindow:window];
        }
        *why = @"window is unavailable; call list_windows again";
        return nil;
    }, length, failure);
}

unsigned char *cu_capture_screen(size_t *length, char **failure) {
    return capture("screen", NO, ^SCContentFilter *(SCShareableContent *content, NSString * __autoreleasing *why) {
        CGDirectDisplayID main = CGMainDisplayID();
        // Leave out this process's windows: the agent cursor overlay is for people watching, not for the agent.
        NSMutableArray<SCWindow *> *own = [NSMutableArray array];
        for (SCWindow *window in content.windows)
            if (window.owningApplication.processID == getpid()) [own addObject:window];
        for (SCDisplay *display in content.displays) {
            if (display.displayID == main) return [[SCContentFilter alloc] initWithDisplay:display excludingWindows:own];
        }
        *why = @"the main display is unavailable";
        return nil;
    }, length, failure);
}

static AXUIElementRef appElement(int pid, int index) {
    NSArray *saved = appElements[@(pid)];
    if (index < 0 || (NSUInteger)index >= saved.count) return NULL;
    return (__bridge AXUIElementRef)saved[index];
}

static BOOL secureText(AXUIElementRef element) {
    return [attribute(element, kAXSubroleAttribute) isEqual:@"AXSecureTextField"] ||
           [attribute(element, kAXRoleAttribute) isEqual:@"AXSecureTextField"];
}

int cu_action(int pid, int index, const char *name) {
    @autoreleasepool {
        AXUIElementRef element = appElement(pid, index);
        if (!element) return kAXErrorIllegalArgument;
        NSString *requested = [@(name) stringByReplacingOccurrencesOfString:@" " withString:@""].lowercaseString;
        CFArrayRef actionsRef = NULL;
        AXError error = AXUIElementCopyActionNames(element, &actionsRef);
        if (error != kAXErrorSuccess) return error;
        NSArray *actions = CFBridgingRelease(actionsRef);
        for (NSString *action in actions) {
            NSString *lower = action.lowercaseString;
            NSString *withoutPrefix = [lower hasPrefix:@"ax"] ? [lower substringFromIndex:2] : lower;
            if ([lower isEqual:requested] || [withoutPrefix isEqual:requested])
                return AXUIElementPerformAction(element, (__bridge CFStringRef)action);
        }
        return kAXErrorActionUnsupported;
    }
}

int cu_set_value(int pid, int index, const char *value) {
    @autoreleasepool {
        AXUIElementRef element = appElement(pid, index);
        if (!element || secureText(element)) return kAXErrorIllegalArgument;
        return AXUIElementSetAttributeValue(element, kAXValueAttribute, (__bridge CFStringRef)@(value));
    }
}

int cu_select_text(int pid, int index, const char *text, const char *prefix, const char *suffix, int mode) {
    @autoreleasepool {
        AXUIElementRef element = appElement(pid, index);
        if (!element || secureText(element)) return kAXErrorIllegalArgument;
        NSString *value = attribute(element, kAXValueAttribute);
        NSString *needle = @(text);
        NSString *before = @(prefix);
        NSString *after = @(suffix);
        if (![value isKindOfClass:NSString.class] || !needle.length) return kAXErrorNoValue;
        NSString *search = [NSString stringWithFormat:@"%@%@%@", before, needle, after];
        NSRange found = [value rangeOfString:search options:NSLiteralSearch];
        if (found.location == NSNotFound) return kAXErrorNoValue;
        CFRange selection = CFRangeMake(found.location + before.length, needle.length);
        if (mode == 2) selection.location += selection.length;
        if (mode != 0) selection.length = 0;
        AXValueRef range = AXValueCreate(kAXValueTypeCFRange, &selection);
        if (!range) return kAXErrorFailure;
        AXError result = AXUIElementSetAttributeValue(element, kAXSelectedTextRangeAttribute, range);
        CFRelease(range);
        return result;
    }
}

int cu_element_position(int pid, int index, double *x, double *y) {
    @autoreleasepool {
        AXUIElementRef element = appElement(pid, index);
        if (!element) return 0;
        id position = attribute(element, kAXPositionAttribute);
        id size = attribute(element, kAXSizeAttribute);
        if (!position || !size || CFGetTypeID((__bridge CFTypeRef)position) != AXValueGetTypeID() ||
            CFGetTypeID((__bridge CFTypeRef)size) != AXValueGetTypeID()) return 0;
        CGPoint point;
        CGSize dimensions;
        if (!AXValueGetValue((__bridge AXValueRef)position, kAXValueTypeCGPoint, &point) ||
            !AXValueGetValue((__bridge AXValueRef)size, kAXValueTypeCGSize, &dimensions)) return 0;
        *x = point.x + dimensions.width / 2;
        *y = point.y + dimensions.height / 2;
        return 1;
    }
}

int cu_paste(int pid, const char *text, const char *format, const char *html, bool sensitive) {
    @autoreleasepool {
        NSPasteboard *pasteboard = NSPasteboard.generalPasteboard;
        NSInteger originalCount = pasteboard.changeCount;
        NSMutableArray<NSPasteboardItem *> *previous = [NSMutableArray array];
        for (NSPasteboardItem *item in pasteboard.pasteboardItems) {
            NSPasteboardItem *copy = [[NSPasteboardItem alloc] init];
            for (NSPasteboardType type in item.types) {
                NSData *data = [item dataForType:type];
                if (!data || ![copy setData:data forType:type]) return 0;
            }
            [previous addObject:copy];
        }
        if (pasteboard.changeCount != originalCount) return 0;
        NSPasteboardItem *replacement = [[NSPasteboardItem alloc] init];
        NSString *value = @(text);
        if (![replacement setString:value forType:NSPasteboardTypeString]) return 0;
        if (html[0] && ![replacement setString:@(html) forType:NSPasteboardTypeHTML]) return 0;
        if (strcmp(format, "md") == 0 && ![replacement setString:value forType:@"net.daringfireball.markdown"]) return 0;
        if (sensitive && (![replacement setData:NSData.data forType:@"org.nspasteboard.TransientType"] ||
                          ![replacement setData:NSData.data forType:@"org.nspasteboard.ConcealedType"])) return 0;
        if (pasteboard.changeCount != originalCount) return 0;

        NSPasteboardContentsOptions options = sensitive ? NSPasteboardContentsCurrentHostOnly : 0;
        NSInteger temporaryCount = [pasteboard prepareForNewContentsWithOptions:options];
        if (pasteboard.changeCount != temporaryCount) return 0;
        BOOL written = [pasteboard writeObjects:@[replacement]];
        if (written) temporaryCount = pasteboard.changeCount;
        int result = written && pasteboard.changeCount == temporaryCount ? cu_key(pid, 9, kCGEventFlagMaskCommand) : 0;
        if (result) usleep(250000);
        if (pasteboard.changeCount == temporaryCount) {
            [pasteboard prepareForNewContentsWithOptions:options];
            if (previous.count && ![pasteboard writeObjects:previous]) return 0;
        }
        return result;
    }
}

static NSDictionary *applicationInfo(NSBundle *bundle, NSRunningApplication *running) {
    NSString *identifier = bundle.bundleIdentifier ?: running.bundleIdentifier;
    if (!identifier) return nil;
    NSString *display = running.localizedName ?: [bundle objectForInfoDictionaryKey:@"CFBundleDisplayName"] ?:
        [bundle objectForInfoDictionaryKey:@"CFBundleName"] ?: bundle.bundleURL.URLByDeletingPathExtension.lastPathComponent ?: identifier;
    return @{@"id": identifier, @"displayName": display, @"isRunning": (running ? @YES : @NO),
             @"pid": @(running ? running.processIdentifier : 0),
             @"path": bundle.bundlePath ?: running.bundleURL.path ?: @""};
}

static NSArray<NSDictionary *> *applications(void) {
    NSMutableDictionary<NSString *, NSDictionary *> *result = [NSMutableDictionary dictionary];
    NSArray<NSString *> *roots = @[@"/Applications", @"/System/Applications",
        @"/System/Library/CoreServices/Applications", [NSHomeDirectory() stringByAppendingPathComponent:@"Applications"]];
    NSFileManager *manager = NSFileManager.defaultManager;
    for (NSString *path in roots) {
        NSURL *root = [NSURL fileURLWithPath:path isDirectory:YES];
        NSDirectoryEnumerator *entries = [manager enumeratorAtURL:root includingPropertiesForKeys:nil
            options:NSDirectoryEnumerationSkipsHiddenFiles errorHandler:^BOOL(NSURL *url, NSError *error) { return YES; }];
        for (NSURL *url in entries) {
            if ([url.pathExtension.lowercaseString isEqual:@"app"]) {
                [entries skipDescendants];
                NSDictionary *info = applicationInfo([NSBundle bundleWithURL:url], nil);
                if (info && !result[info[@"id"]]) result[info[@"id"]] = info;
            }
        }
    }
    for (NSRunningApplication *app in NSWorkspace.sharedWorkspace.runningApplications) {
        if (app.activationPolicy != NSApplicationActivationPolicyRegular || app.terminated) continue;
        NSDictionary *info = applicationInfo(nil, app);
        if (info) result[info[@"id"]] = info;
    }
    return [result.allValues sortedArrayUsingComparator:^NSComparisonResult(NSDictionary *a, NSDictionary *b) {
        NSComparisonResult display = [a[@"displayName"] localizedCaseInsensitiveCompare:b[@"displayName"]];
        return display == NSOrderedSame ? [a[@"id"] compare:b[@"id"]] : display;
    }];
}

char *cu_apps(int offset, int limit) {
    @autoreleasepool {
        NSArray *all = applications();
        NSUInteger start = MIN((NSUInteger)offset, all.count);
        NSUInteger length = MIN((NSUInteger)limit, all.count - start);
        return json(@{@"apps": [all subarrayWithRange:NSMakeRange(start, length)],
                      @"offset": @(offset), @"page_size": @(limit), @"total": @(all.count)});
    }
}

char *cu_app(const char *identifier) {
    @autoreleasepool {
        NSString *target = @(identifier);
        NSURL *url = [NSWorkspace.sharedWorkspace URLForApplicationWithBundleIdentifier:target];
        if ([target hasPrefix:@"/"]) url = [NSURL fileURLWithPath:target];
        NSBundle *bundle = url ? [NSBundle bundleWithURL:url] : nil;
        if (bundle.bundleIdentifier) {
            NSRunningApplication *running = [NSRunningApplication runningApplicationsWithBundleIdentifier:bundle.bundleIdentifier].firstObject;
            return json(applicationInfo(bundle, running));
        }
        NSDictionary *match = nil;
        for (NSDictionary *app in applications()) {
            if ([app[@"id"] caseInsensitiveCompare:target] == NSOrderedSame) return json(app);
            if ([app[@"displayName"] caseInsensitiveCompare:target] != NSOrderedSame) continue;
            if (match) return NULL;
            match = app;
        }
        return match ? json(match) : NULL;
    }
}
