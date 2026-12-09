#import <AppKit/AppKit.h>
#import <QuartzCore/QuartzCore.h>
#import "native.h"
#include <unistd.h>

// The agent cursor: a click-through overlay above every window that shows where the agent's pointer acts, drawn like
// the cursor in `ui-harness video`: a white arrow, a ring on click and a path for drags. It lives on the main
// thread's run loop; every call from Go hops onto it. Captures leave out this process's windows (cu_capture_screen).

static const CFTimeInterval glide = 0.3, idle = 3;
static NSMutableArray<NSWindow *> *overlays;
static NSMutableArray<CALayer *> *canvases;
static NSMutableArray<NSValue *> *displays; // each overlay's display bounds, in global top-left coordinates
static CAShapeLayer *arrow;
static BOOL shown;
static NSUInteger generation;

static CGColorRef rgba(CGFloat r, CGFloat g, CGFloat b, CGFloat a) {
    return (CGColorRef)CFAutorelease(CGColorCreateSRGB(r, g, b, a));
}

static CAShapeLayer *makeArrow(void) {
    // The video template's arrow (18.1 units tall), scaled to 27 points, tip at the layer's origin.
    static const CGFloat outline[][2] = {{0, 0}, {0, 16.5}, {3.9, 12.8}, {6.3, 18.1}, {9.3, 16.8}, {6.9, 11.6}, {12.2, 11.4}};
    const CGFloat k = 27 / 18.1;
    CGMutablePathRef path = CGPathCreateMutable();
    for (size_t i = 0; i < sizeof outline / sizeof outline[0]; i++) {
        if (i == 0) CGPathMoveToPoint(path, NULL, outline[i][0] * k, outline[i][1] * k);
        else CGPathAddLineToPoint(path, NULL, outline[i][0] * k, outline[i][1] * k);
    }
    CGPathCloseSubpath(path);
    CAShapeLayer *layer = [CAShapeLayer layer];
    layer.path = path;
    CGPathRelease(path);
    layer.bounds = CGRectMake(0, 0, 13 * k, 19 * k);
    layer.anchorPoint = CGPointZero;
    layer.fillColor = rgba(1, 1, 1, 1);
    layer.strokeColor = rgba(0.067, 0.067, 0.067, 1);
    layer.lineWidth = 1.1 * k;
    layer.lineJoin = kCALineJoinRound;
    layer.shadowColor = rgba(0, 0, 0, 1);
    layer.shadowOpacity = 0.45;
    layer.shadowRadius = 2.5;
    layer.shadowOffset = CGSizeMake(0, 2);
    layer.opacity = 0;
    layer.zPosition = 1;
    return layer;
}

static void build(void) {
    for (NSWindow *window in overlays) [window orderOut:nil];
    overlays = [NSMutableArray array];
    canvases = [NSMutableArray array];
    displays = [NSMutableArray array];
    [arrow removeFromSuperlayer];
    shown = NO;
    arrow.opacity = 0;
    for (NSScreen *screen in NSScreen.screens) {
        CGDirectDisplayID display = [screen.deviceDescription[@"NSScreenNumber"] unsignedIntValue];
        NSWindow *window = [[NSWindow alloc] initWithContentRect:screen.frame styleMask:NSWindowStyleMaskBorderless
                                                         backing:NSBackingStoreBuffered defer:NO];
        window.releasedWhenClosed = NO;
        window.opaque = NO;
        window.backgroundColor = NSColor.clearColor;
        window.hasShadow = NO;
        window.ignoresMouseEvents = YES;
        window.level = NSScreenSaverWindowLevel;
        window.animationBehavior = NSWindowAnimationBehaviorNone;
        window.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorStationary |
                                    NSWindowCollectionBehaviorFullScreenAuxiliary | NSWindowCollectionBehaviorIgnoresCycle;
        window.accessibilityElement = NO;
        [window setFrame:screen.frame display:NO];
        NSView *view = window.contentView;
        view.wantsLayer = YES;
        CALayer *canvas = [CALayer layer];
        canvas.geometryFlipped = YES;
        canvas.frame = view.bounds;
        [view.layer addSublayer:canvas];
        [window orderFrontRegardless];
        [overlays addObject:window];
        [canvases addObject:canvas];
        [displays addObject:[NSValue valueWithRect:NSRectFromCGRect(CGDisplayBounds(display))]];
    }
}

// canvasAt finds the overlay showing global point p and gives p in its canvas.
static CALayer *canvasAt(CGPoint p, CGPoint *local) {
    for (NSUInteger i = 0; i < displays.count; i++) {
        CGRect bounds = NSRectToCGRect(displays[i].rectValue);
        if (!CGRectContainsPoint(bounds, p)) continue;
        *local = CGPointMake(p.x - bounds.origin.x, p.y - bounds.origin.y);
        return canvases[i];
    }
    return nil;
}

// hideLater fades the cursor out once the agent has been idle for a while.
static void hideLater(void) {
    NSUInteger current = ++generation;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(idle * NSEC_PER_SEC)), dispatch_get_main_queue(), ^{
        if (current != generation) return;
        [CATransaction begin];
        [CATransaction setAnimationDuration:0.4];
        arrow.opacity = 0;
        [CATransaction commit];
        shown = NO;
    });
}

// moveTo shows the arrow at p, gliding from where it was on the same display, and says whether it glides.
static BOOL moveTo(CGPoint p) {
    CGPoint local;
    CALayer *canvas = canvasAt(p, &local);
    if (!canvas) return NO;
    BOOL glides = shown && arrow.superlayer == canvas;
    [CATransaction begin];
    [CATransaction setDisableActions:!glides];
    [CATransaction setAnimationDuration:glide];
    [CATransaction setAnimationTimingFunction:[CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseInEaseOut]];
    if (arrow.superlayer != canvas) [canvas addSublayer:arrow];
    arrow.position = local;
    [CATransaction commit];
    if (!shown) {
        [CATransaction begin];
        [CATransaction setAnimationDuration:0.15];
        arrow.opacity = 1;
        [CATransaction commit];
        shown = YES;
    }
    hideLater();
    return glides;
}

// fade runs a layer's animation and removes the layer when it ends.
static void fade(CALayer *layer, CAAnimation *animation) {
    [CATransaction begin];
    [CATransaction setCompletionBlock:^{ [layer removeFromSuperlayer]; }];
    [layer addAnimation:animation forKey:@"fade"];
    [CATransaction commit];
}

static void ripple(CGPoint p) {
    CGPoint local;
    CALayer *canvas = canvasAt(p, &local);
    if (!canvas) return;
    const CGFloat outer = 41;
    CAShapeLayer *ring = [CAShapeLayer layer];
    ring.frame = CGRectMake(local.x - outer, local.y - outer, 2 * outer, 2 * outer);
    CGPathRef circle = CGPathCreateWithEllipseInRect(ring.bounds, NULL);
    ring.path = circle;
    CGPathRelease(circle);
    ring.fillColor = NULL;
    ring.strokeColor = rgba(1, 1, 1, 0.8);
    ring.lineWidth = 2.5;
    ring.opacity = 0;
    CAShapeLayer *ticks = [CAShapeLayer layer];
    ticks.frame = ring.frame;
    CGMutablePathRef lines = CGPathCreateMutable();
    for (int side = 0; side < 4; side++) {
        CGFloat dx = side == 0 ? -1 : side == 1 ? 1 : 0, dy = side == 2 ? -1 : side == 3 ? 1 : 0;
        CGPathMoveToPoint(lines, NULL, outer + dx * 12, outer + dy * 12);
        CGPathAddLineToPoint(lines, NULL, outer + dx * 34, outer + dy * 34);
    }
    ticks.path = lines;
    CGPathRelease(lines);
    ticks.strokeColor = rgba(110 / 255.0, 231 / 255.0, 1, 0.5);
    ticks.lineWidth = 1.5;
    ticks.opacity = 0;
    [canvas addSublayer:ring];
    [canvas addSublayer:ticks];

    CABasicAnimation *grow = [CABasicAnimation animationWithKeyPath:@"transform.scale"];
    grow.fromValue = @(7 / outer);
    grow.toValue = @1;
    grow.timingFunction = [CAMediaTimingFunction functionWithControlPoints:0.33 :1 :0.68 :1];
    CABasicAnimation *vanish = [CABasicAnimation animationWithKeyPath:@"opacity"];
    vanish.fromValue = @1;
    vanish.toValue = @0;
    CAAnimationGroup *group = [CAAnimationGroup animation];
    group.animations = @[grow, vanish];
    group.duration = 0.5;
    fade(ring, group);
    CABasicAnimation *tickVanish = [vanish copy];
    tickVanish.duration = 0.5;
    fade(ticks, tickVanish);
}

static void trail(CGPoint from, CGPoint to) {
    CGPoint start, end;
    CALayer *canvas = canvasAt(from, &start);
    if (!canvas || canvasAt(to, &end) != canvas) return;
    CAShapeLayer *line = [CAShapeLayer layer];
    line.frame = canvas.bounds;
    CGMutablePathRef path = CGPathCreateMutable();
    CGPathMoveToPoint(path, NULL, start.x, start.y);
    CGPathAddLineToPoint(path, NULL, end.x, end.y);
    line.path = path;
    CGPathRelease(path);
    line.strokeColor = rgba(110 / 255.0, 231 / 255.0, 1, 0.9);
    line.lineWidth = 3;
    line.lineCap = kCALineCapRound;
    line.opacity = 0;
    [canvas addSublayer:line];
    CABasicAnimation *draw = [CABasicAnimation animationWithKeyPath:@"strokeEnd"];
    draw.fromValue = @0;
    draw.toValue = @1;
    draw.duration = glide;
    draw.timingFunction = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseInEaseOut];
    CAKeyframeAnimation *opacity = [CAKeyframeAnimation animationWithKeyPath:@"opacity"];
    opacity.values = @[@1, @1, @0];
    opacity.keyTimes = @[@0, @0.6, @1];
    CAAnimationGroup *group = [CAAnimationGroup animation];
    group.animations = @[draw, opacity];
    group.duration = 1.2;
    draw.fillMode = kCAFillModeForwards;
    fade(line, group);
}

// onMain runs block on the main thread's run loop and waits for it.
static BOOL onMain(BOOL (^block)(void)) {
    __block BOOL result = NO;
    dispatch_sync(dispatch_get_main_queue(), ^{ result = block(); });
    return result;
}

void cu_cursor_move(double x, double y) {
    if (onMain(^BOOL { return moveTo(CGPointMake(x, y)); })) usleep((useconds_t)(glide * 1e6));
}

void cu_cursor_click(double x, double y) {
    onMain(^BOOL { ripple(CGPointMake(x, y)); return YES; });
}

void cu_cursor_drag(double x, double y, double toX, double toY) {
    cu_cursor_move(x, y);
    onMain(^BOOL {
        trail(CGPointMake(x, y), CGPointMake(toX, toY));
        return moveTo(CGPointMake(toX, toY));
    });
    usleep((useconds_t)(glide * 1e6));
}

void cu_cursor_run(void) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
        arrow = makeArrow();
        build();
        [NSNotificationCenter.defaultCenter addObserverForName:NSApplicationDidChangeScreenParametersNotification
                                                        object:nil queue:NSOperationQueue.mainQueue
                                                    usingBlock:^(NSNotification *note) { build(); }];
    }
    [NSApp run];
}
