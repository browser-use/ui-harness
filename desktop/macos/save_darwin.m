#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <Carbon/Carbon.h>
#import "native.h"
#include <unistd.h>

static id axValue(id element, CFStringRef attribute) {
    CFTypeRef value = NULL;
    if (!element || AXUIElementCopyAttributeValue((__bridge AXUIElementRef)element, attribute, &value) != kAXErrorSuccess)
        return nil;
    return CFBridgingRelease(value);
}

static id findControl(id root, BOOL visitSheets, BOOL (^matches)(id, NSString *), int depth, int *budget,
                      NSTimeInterval deadline) {
    if (!root || depth > 9 || *budget <= 0 || NSProcessInfo.processInfo.systemUptime >= deadline) return nil;
    --*budget;
    NSString *role = axValue(root, kAXRoleAttribute);
    if (depth && !visitSheets && [role isEqual:@"AXSheet"]) return nil;
    if (matches(root, role)) return root;
    // File listings and toolbar menus cannot contain the dialog's filename or Save controls.
    if ([@[@"AXBrowser", @"AXOutline", @"AXTable", @"AXMenu", @"AXScrollArea"] containsObject:role ?: @""]) return nil;
    for (id child in axValue(root, kAXChildrenAttribute)) {
        id match = findControl(child, visitSheets, matches, depth + 1, budget, deadline);
        if (match) return match;
    }
    return nil;
}

static BOOL editableText(id element, NSString *role, BOOL allowSearch) {
    if (![role isEqual:@"AXTextField"] && ![role isEqual:@"AXComboBox"]) return NO;
    NSString *subrole = axValue(element, kAXSubroleAttribute);
    if ((!allowSearch && [subrole isEqual:@"AXSearchField"]) || [subrole isEqual:@"AXSecureTextField"]) return NO;
    Boolean settable = false;
    return AXUIElementIsAttributeSettable((__bridge AXUIElementRef)element, kAXValueAttribute, &settable) ==
        kAXErrorSuccess && settable;
}

static id namedButton(id root, NSArray<NSString *> *titles, BOOL visitSheets, NSTimeInterval deadline) {
    int budget = 120;
    return findControl(root, visitSheets, ^BOOL(id element, NSString *role) {
        return [role isEqual:@"AXButton"] && [titles containsObject:axValue(element, kAXTitleAttribute) ?: @""];
    }, 0, &budget, deadline);
}

static id filenameField(id panel, NSTimeInterval deadline) {
    // Prefer the field labelled by AppKit. Some versions expose an unlabelled filename field.
    int budget = 120;
    __block id soleField = nil;
    __block BOOL several = NO;
    id labelled = findControl(panel, NO, ^BOOL(id element, NSString *role) {
        if (!editableText(element, role, NO)) return NO;
        several |= soleField != nil;
        soleField = element;
        id label = axValue(element, kAXTitleUIElementAttribute);
        for (id title in @[axValue(element, kAXTitleAttribute) ?: @"",
                           axValue(element, kAXDescriptionAttribute) ?: @"",
                           axValue(label, kAXValueAttribute) ?: @"",
                           axValue(label, kAXTitleAttribute) ?: @""]) {
            if ([title isEqual:@"Save As:"] || [title isEqual:@"Save As"] || [title isEqual:@"Name:"]) return YES;
        }
        return NO;
    }, 0, &budget, deadline);
    if (labelled) return labelled;
    return !several && budget > 0 && NSProcessInfo.processInfo.systemUptime < deadline ? soleField : nil;
}

static BOOL setText(id element, NSString *value) {
    return cuLiveAllowsInput() &&
        AXUIElementSetAttributeValue((__bridge AXUIElementRef)element, kAXValueAttribute,
                                     (__bridge CFStringRef)value) == kAXErrorSuccess &&
        [axValue(element, kAXValueAttribute) isEqual:value];
}

static BOOL press(id button) {
    return button && cuLiveAllowsInput() &&
        AXUIElementPerformAction((__bridge AXUIElementRef)button, kAXPressAction) == kAXErrorSuccess;
}

static id panelFromElement(id element, NSTimeInterval deadline) {
    for (int depth = 0; element && depth < 10; ++depth, element = axValue(element, kAXParentAttribute)) {
        NSString *role = axValue(element, kAXRoleAttribute);
        if (([role isEqual:@"AXSheet"] || [role isEqual:@"AXWindow"]) &&
            namedButton(element, @[@"Save"], NO, deadline) && filenameField(element, deadline)) return element;
    }
    return nil;
}

static id frontSavePanel(id system, id app, NSTimeInterval deadline) {
    // The focused element may already belong to the open/save-panel XPC service.
    id panel = panelFromElement(axValue(system, kAXFocusedUIElementAttribute), deadline);
    if (panel) return panel;
    panel = panelFromElement(axValue(app, kAXFocusedUIElementAttribute), deadline);
    if (panel) return panel;
    id window = axValue(app, kAXFocusedWindowAttribute);
    int budget = 120;
    panel = findControl(window, YES, ^BOOL(id child, NSString *role) {
        return [role isEqual:@"AXSheet"] && namedButton(child, @[@"Save"], NO, deadline) &&
            filenameField(child, deadline);
    }, 0, &budget, deadline);
    return panel ?: panelFromElement(window, deadline);
}

static id containingDialog(id element) {
    for (int depth = 0; element && depth < 10; ++depth, element = axValue(element, kAXParentAttribute)) {
        NSString *role = axValue(element, kAXRoleAttribute);
        if ([role isEqual:@"AXSheet"] || [role isEqual:@"AXWindow"] || [role isEqual:@"AXPopover"]) return element;
    }
    return nil;
}

static id folderField(id system, id panel, id nameField) {
    id field = axValue(system, kAXFocusedUIElementAttribute);
    if ([field isEqual:nameField] || !editableText(field, axValue(field, kAXRoleAttribute), YES)) return nil;
    // Require a new modal in the same open/save-panel service.
    id modal = containingDialog(field);
    pid_t panelPID = 0, modalPID = 0;
    if (!modal || [modal isEqual:panel] ||
        AXUIElementGetPid((__bridge AXUIElementRef)modal, &modalPID) != kAXErrorSuccess ||
        AXUIElementGetPid((__bridge AXUIElementRef)panel, &panelPID) != kAXErrorSuccess ||
        modalPID != panelPID) return nil;
    return field;
}

static NSArray<NSString *> *extensionButtons(NSString *name) {
    NSString *ext = name.pathExtension;
    if (!ext.length) return @[];
    return @[[NSString stringWithFormat:@"Use .%@", ext],
             [NSString stringWithFormat:@"Use “.%@”", ext],
             [NSString stringWithFormat:@"Keep .%@", ext],
             [NSString stringWithFormat:@"Keep “.%@”", ext]];
}

const char *cu_save_file(const char *filename, const char *directory) {
    @autoreleasepool {
        NSString *name = @(filename), *folder = @(directory);
        pid_t pid = cu_frontmost_pid();
        if (pid < 1) return "no frontmost application";
        id system = CFBridgingRelease(AXUIElementCreateSystemWide());
        id app = CFBridgingRelease(AXUIElementCreateApplication(pid));
        AXUIElementSetMessagingTimeout((__bridge AXUIElementRef)system, 0.3f);
        NSTimeInterval deadline = NSProcessInfo.processInfo.systemUptime + 3;
        id panel = frontSavePanel(system, app, deadline);
        if (!panel) return "no frontmost Save panel with a filename field and Save button";
        id field = filenameField(panel, deadline);
        if (!field || cu_frontmost_pid() != pid || !cuLiveAllowsInput())
            return "Save panel lost focus before folder navigation";
        if (!cu_hid_key(kVK_ANSI_G, kCGEventFlagMaskCommand | kCGEventFlagMaskShift, 0))
            return "could not open Go to Folder";

        deadline = NSProcessInfo.processInfo.systemUptime + 2;
        id pathField = nil;
        while (cu_frontmost_pid() == pid && NSProcessInfo.processInfo.systemUptime < deadline) {
            pathField = folderField(system, panel, field);
            if (pathField) break;
            usleep(60000);
        }
        if (!pathField || cu_frontmost_pid() != pid || !setText(pathField, folder)) return "could not set the Go to Folder path";
        // AppKit resolves the submitted path before dismissing the folder dialog.
        if (cu_frontmost_pid() != pid || ![folderField(system, panel, field) isEqual:pathField] ||
            !cuLiveAllowsInput() || !cu_hid_key(kVK_Return, 0, 0))
            return "could not submit the Go to Folder path";

        deadline = NSProcessInfo.processInfo.systemUptime + 2;
        while (cu_frontmost_pid() == pid && NSProcessInfo.processInfo.systemUptime < deadline) {
            if ([containingDialog(axValue(system, kAXFocusedUIElementAttribute)) isEqual:panel]) break;
            usleep(60000);
        }
        if (cu_frontmost_pid() != pid || NSProcessInfo.processInfo.systemUptime >= deadline)
            return "Go to Folder did not return to the Save panel";
        field = filenameField(panel, deadline);
        if (!field || !setText(field, name)) return "could not set the exact filename in the Save panel";
        id save = namedButton(panel, @[@"Save"], NO, deadline);
        if (cu_frontmost_pid() != pid || !press(save)) return "could not AXPress Save";

        NSArray *keepExtension = extensionButtons(name);
        BOOL confirmed = NO;
        int dismissed = 0;
        deadline = NSProcessInfo.processInfo.systemUptime + 3;
        while (cu_frontmost_pid() == pid && NSProcessInfo.processInfo.systemUptime < deadline) {
            id window = axValue(app, kAXFocusedWindowAttribute);
            if (!confirmed && keepExtension.count) {
                id button = namedButton(panel, keepExtension, YES, deadline) ?:
                    namedButton(window, keepExtension, YES, deadline) ?:
                    namedButton(containingDialog(axValue(system, kAXFocusedUIElementAttribute)), keepExtension, YES, deadline);
                if (button) {
                    if (cu_frontmost_pid() != pid || !press(button)) return "could not AXPress the extension confirmation";
                    confirmed = YES;
                }
            }
            // Give a sheet transition time to settle before reporting that the panel closed.
            id focusedDialog = containingDialog(axValue(system, kAXFocusedUIElementAttribute));
            if (window && ![window isEqual:panel] && [focusedDialog isEqual:window] &&
                ![frontSavePanel(system, app, deadline) isEqual:panel]) {
                if (++dismissed >= 3) return NULL;
            } else {
                dismissed = 0;
            }
            usleep(100000);
        }
        return "Save panel did not close after AXPress Save; check for an additional dialog";
    }
}
