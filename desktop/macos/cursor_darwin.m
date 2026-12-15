#import <AppKit/AppKit.h>
#import <QuartzCore/QuartzCore.h>
#import "native.h"
#include <math.h>
#include <stdlib.h>
#include <unistd.h>

// The agent cursor: a click-through overlay above every window that shows where the agent's pointer acts. It follows
// Codex Desktop's computer-use cursor, measured from OpenAI's launch footage: a navigation arrow that turns to face
// where it travels, filled with the wallpaper colour behind it inside a white outline and a soft fog of the same
// colour; it glides on a gentle arc with spring timing, wiggles while it waits and presses on a click.
// It lives on the main thread's run loop; every call from Go hops onto it. Captures leave out this process's windows
// (cu_capture_screen).

static const CFTimeInterval glide = 1.0;       // the whole glide, settle included
static const CFTimeInterval arrive = 0.8;      // by then 97% of the way: actions wait this long
static const CFTimeInterval idle = 15;         // fade out after this long without an action
static const int steps = 60;

static NSMutableArray<NSWindow *> *overlays;
static NSMutableArray<CALayer *> *canvases;
static NSMutableArray<NSValue *> *displays;    // each overlay's display bounds, in global top-left coordinates
static NSMutableArray *wallpapers;             // per display: NSData of a small RGBA sample of its wallpaper, or NSNull
static CALayer *cursor;                        // at the tip, turned to the heading
static CAShapeLayer *arrow;
static CAGradientLayer *fog;
static BOOL shown;
static CGPoint at;                             // where the tip is, global
static CGFloat heading = -M_PI_2;              // where the arrow points, y down (up)
static NSUInteger generation;
static NSUInteger layout;                      // counts display rebuilds, so a late wallpaper sample is dropped

enum { sampleW = 48, sampleH = 27 };

// progress is how far along a glide is after t seconds: a critically damped spring after a short lead-in, as measured.
double cu_cursor_progress(double t) {
    double u = fmax(0, t - 0.1) * 7.5;
    return t >= glide ? 1 : 1 - (1 + u) * exp(-u);
}

static NSData *sampleWallpaper(NSURL *url) {
    NSImage *image = url ? [[NSImage alloc] initWithContentsOfURL:url] : nil;
    CGImageRef cg = [image CGImageForProposedRect:NULL context:nil hints:nil];
    if (!cg) return nil;
    NSMutableData *pixels = [NSMutableData dataWithLength:sampleW * sampleH * 4];
    CGColorSpaceRef space = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    CGContextRef context = CGBitmapContextCreate(pixels.mutableBytes, sampleW, sampleH, 8, sampleW * 4, space,
                                                 kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big);
    CGColorSpaceRelease(space);
    if (!context) return nil;
    // macOS fills the screen with the picture: crop it to the screen's shape around its center.
    CGFloat iw = CGImageGetWidth(cg), ih = CGImageGetHeight(cg);
    // Scale to fill a sampleW x sampleH box with the screen's shape (sampleW:sampleH is close to most screens).
    CGFloat scale = fmax(sampleW / iw, sampleH / ih);
    CGRect drawn = CGRectMake((sampleW - iw * scale) / 2, (sampleH - ih * scale) / 2, iw * scale, ih * scale);
    CGContextDrawImage(context, drawn, cg);
    CGContextRelease(context);
    return pixels;
}

// tint is the cursor's colour over global point p: the wallpaper behind it, more saturated and darker.
static NSColor *tint(CGPoint p) {
    NSColor *base = nil;
    for (NSUInteger i = 0; i < displays.count; i++) {
        CGRect bounds = NSRectToCGRect(displays[i].rectValue);
        if (!CGRectContainsPoint(bounds, p) || ![wallpapers[i] isKindOfClass:NSData.class]) continue;
        const uint8_t *px = [wallpapers[i] bytes];
        int x = MIN(sampleW - 1, (int)((p.x - bounds.origin.x) / bounds.size.width * sampleW));
        int y = MIN(sampleH - 1, (int)((p.y - bounds.origin.y) / bounds.size.height * sampleH));
        // the bitmap's first row is the picture's bottom
        const uint8_t *c = px + ((sampleH - 1 - y) * sampleW + x) * 4;
        base = [NSColor colorWithSRGBRed:c[0] / 255.0 green:c[1] / 255.0 blue:c[2] / 255.0 alpha:1];
    }
    if (!base) base = [NSColor.controlAccentColor colorUsingColorSpace:NSColorSpace.sRGBColorSpace];
    CGFloat h, s, b, a;
    [base getHue:&h saturation:&s brightness:&b alpha:&a];
    return [NSColor colorWithHue:h saturation:fmin(1, s * 1.5 + 0.2) brightness:fmin(0.78, fmax(0.3, b * 0.72)) alpha:1];
}

static void paint(NSColor *color) {
    arrow.fillColor = color.CGColor;
    fog.colors = @[(__bridge id)[color colorWithAlphaComponent:0.5].CGColor,
                   (__bridge id)[color colorWithAlphaComponent:0.22].CGColor,
                   (__bridge id)[color colorWithAlphaComponent:0].CGColor];
}

static void makeCursor(void) {
    cursor = [CALayer layer];
    cursor.bounds = CGRectZero;
    cursor.opacity = 0;
    cursor.zPosition = 1;

    // A navigation arrow pointing up, its tip at the origin (y down): 15 by 18 points with a notched base.
    CGMutablePathRef path = CGPathCreateMutable();
    CGPathMoveToPoint(path, NULL, 0, 0);
    CGPathAddLineToPoint(path, NULL, 7.5, 18);
    CGPathAddLineToPoint(path, NULL, 0, 13.5);
    CGPathAddLineToPoint(path, NULL, -7.5, 18);
    CGPathCloseSubpath(path);
    arrow = [CAShapeLayer layer];
    arrow.path = path;
    CGPathRelease(path);
    arrow.bounds = CGRectZero;
    arrow.strokeColor = NSColor.whiteColor.CGColor;
    arrow.lineWidth = 3;
    arrow.lineJoin = kCALineJoinRound;
    arrow.shadowColor = NSColor.blackColor.CGColor;
    arrow.shadowOpacity = 0.22;
    arrow.shadowRadius = 2;
    arrow.shadowOffset = CGSizeMake(0, 1);

    fog = [CAGradientLayer layer];
    fog.type = kCAGradientLayerRadial;
    fog.startPoint = CGPointMake(0.5, 0.5);
    fog.endPoint = CGPointMake(1, 1);
    fog.locations = @[@0, @0.45, @1];
    fog.bounds = CGRectMake(0, 0, 60, 60);
    fog.position = CGPointMake(0, 11);

    [cursor addSublayer:fog];
    [cursor addSublayer:arrow];
    paint(tint(CGPointZero));
}

static void build(void) {
    for (NSWindow *window in overlays) [window orderOut:nil];
    overlays = [NSMutableArray array];
    canvases = [NSMutableArray array];
    displays = [NSMutableArray array];
    wallpapers = [NSMutableArray array];
    [cursor removeFromSuperlayer];
    [cursor removeAllAnimations];
    cursor.opacity = 0;
    shown = NO;
    NSUInteger current = ++layout;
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
        // Decoding a wallpaper can be slow: sample it in the background and use the accent colour until then.
        [wallpapers addObject:NSNull.null];
        NSUInteger index = wallpapers.count - 1;
        NSURL *url = [NSWorkspace.sharedWorkspace desktopImageURLForScreen:screen];
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
            NSData *sample = sampleWallpaper(url);
            if (!sample) return;
            dispatch_async(dispatch_get_main_queue(), ^{
                if (current != layout) return;
                wallpapers[index] = sample;
                if (shown) paint(tint(at));
            });
        });
    }
}

// canvasAt finds the overlay showing global point p and gives its display's origin.
static CALayer *canvasAt(CGPoint p, CGPoint *origin) {
    for (NSUInteger i = 0; i < displays.count; i++) {
        CGRect bounds = NSRectToCGRect(displays[i].rectValue);
        if (!CGRectContainsPoint(bounds, p)) continue;
        *origin = bounds.origin;
        return canvases[i];
    }
    return nil;
}

static void wiggle(void) {
    // While the agent thinks between actions, the arrow sways about its heading.
    CAKeyframeAnimation *sway = [CAKeyframeAnimation animationWithKeyPath:@"transform.rotation.z"];
    sway.values = @[@0, @0.35, @0, @-0.2, @0];
    sway.keyTimes = @[@0, @0.3, @0.55, @0.8, @1];
    sway.duration = 1.8;
    sway.additive = YES;
    sway.repeatCount = HUGE_VALF;
    sway.timingFunction = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseInEaseOut];
    [cursor addAnimation:sway forKey:@"wiggle"];
}

// later runs block after delay unless another glide, click or hide has started since.
static void later(CFTimeInterval delay, void (^block)(void)) {
    NSUInteger current = generation;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(delay * NSEC_PER_SEC)), dispatch_get_main_queue(), ^{
        if (current == generation) block();
    });
}

static void settle(void) {
    generation++;
    later(glide, ^{
        wiggle();
        later(idle - glide, ^{
            generation++;
            [cursor removeAnimationForKey:@"wiggle"];
            [CATransaction begin];
            [CATransaction setAnimationDuration:0.4];
            cursor.opacity = 0;
            [CATransaction commit];
            shown = NO;
        });
    });
}

static CGPoint bezier(CGPoint a, CGPoint b, CGPoint c, CGPoint d, double s, CGPoint *tangent) {
    double r = 1 - s;
    tangent->x = 3 * r * r * (b.x - a.x) + 6 * r * s * (c.x - b.x) + 3 * s * s * (d.x - c.x);
    tangent->y = 3 * r * r * (b.y - a.y) + 6 * r * s * (c.y - b.y) + 3 * s * s * (d.y - c.y);
    return CGPointMake(r * r * r * a.x + 3 * r * r * s * b.x + 3 * r * s * s * c.x + s * s * s * d.x,
                       r * r * r * a.y + 3 * r * r * s * b.y + 3 * r * s * s * c.y + s * s * s * d.y);
}

// glideTo moves the tip to global point p, on an arc when curved, and says whether it moves at all.
static BOOL glideTo(CGPoint p, BOOL curved) {
    CGPoint origin;
    CALayer *canvas = canvasAt(p, &origin);
    if (!canvas) return NO;
    CGPoint start = at;
    BOOL appear = !shown || cursor.superlayer != canvas;
    if (appear) {
        // Fly in from just below and to the right of the target, fading in; a drag that crosses displays jumps.
        start = curved ? CGPointMake(p.x + 60, p.y + 80) : p;
        [cursor removeFromSuperlayer];
        [canvas addSublayer:cursor];
    }
    [cursor removeAnimationForKey:@"wiggle"];
    [cursor removeAnimationForKey:@"move"];
    [cursor removeAnimationForKey:@"turn"];
    CGPoint a = CGPointMake(start.x - origin.x, start.y - origin.y), d = CGPointMake(p.x - origin.x, p.y - origin.y);
    double dx = d.x - a.x, dy = d.y - a.y, distance = hypot(dx, dy);
    BOOL moves = distance >= 1;
    if (moves) {
        // A gentle arc, bowed to a random side by 15–30% of the distance.
        double bow = curved ? (0.15 + 0.15 * drand48()) * (drand48() < 0.5 ? -1 : 1) : 0;
        CGPoint normal = CGPointMake(-dy * bow, dx * bow);
        CGPoint b = CGPointMake(a.x + dx * 0.3 + normal.x, a.y + dy * 0.3 + normal.y);
        CGPoint c = CGPointMake(a.x + dx * 0.8 + normal.x * 0.6, a.y + dy * 0.8 + normal.y * 0.6);
        NSMutableArray *positions = [NSMutableArray array], *angles = [NSMutableArray array], *times = [NSMutableArray array];
        double angle = heading;
        for (int i = 0; i <= steps; i++) {
            double t = glide * i / steps;
            CGPoint tangent = CGPointMake(dx, dy);
            double progress = cu_cursor_progress(t);
            // A straight slide moves exactly as cu_drag_glide's events do.
            CGPoint q = curved ? bezier(a, b, c, d, progress, &tangent) : CGPointMake(a.x + dx * progress, a.y + dy * progress);
            if (hypot(tangent.x, tangent.y) > 1e-6) {
                double want = atan2(tangent.y, tangent.x);
                angle += remainder(want - angle, 2 * M_PI); // the short way round
            }
            [positions addObject:[NSValue valueWithPoint:NSPointFromCGPoint(q)]];
            [angles addObject:@(angle + M_PI_2)];
            [times addObject:@((double)i / steps)];
        }
        heading = angle;
        CAKeyframeAnimation *move = [CAKeyframeAnimation animationWithKeyPath:@"position"];
        move.values = positions;
        move.keyTimes = times;
        move.duration = glide;
        CAKeyframeAnimation *turn = [CAKeyframeAnimation animationWithKeyPath:@"transform.rotation.z"];
        turn.values = angles;
        turn.keyTimes = times;
        turn.duration = glide;
        [cursor addAnimation:move forKey:@"move"];
        [cursor addAnimation:turn forKey:@"turn"];
    }
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    cursor.position = d;
    cursor.transform = CATransform3DMakeRotation(heading + M_PI_2, 0, 0, 1);
    [CATransaction commit];
    [CATransaction begin];
    [CATransaction setAnimationDuration:appear ? 0 : glide];
    paint(tint(p));
    [CATransaction commit];
    if (appear) {
        [CATransaction begin];
        [CATransaction setAnimationDuration:0.25];
        cursor.opacity = 1;
        [CATransaction commit];
    }
    shown = YES;
    at = p;
    settle();
    return moves;
}

static void press(void) {
    [cursor removeAnimationForKey:@"wiggle"];
    CAKeyframeAnimation *squeeze = [CAKeyframeAnimation animationWithKeyPath:@"transform.scale"];
    squeeze.values = @[@1, @0.85, @1];
    squeeze.keyTimes = @[@0, @0.35, @1];
    squeeze.duration = 0.22;
    [arrow addAnimation:squeeze forKey:@"press"];
    CAKeyframeAnimation *gather = [CAKeyframeAnimation animationWithKeyPath:@"transform.scale"];
    gather.values = @[@1, @0.45, @1];
    gather.keyTimes = @[@0, @0.3, @1];
    CAKeyframeAnimation *dim = [CAKeyframeAnimation animationWithKeyPath:@"opacity"];
    dim.values = @[@1, @0.35, @1];
    dim.keyTimes = @[@0, @0.3, @1];
    CAAnimationGroup *pulse = [CAAnimationGroup animation];
    pulse.animations = @[gather, dim];
    pulse.duration = 0.45;
    [fog addAnimation:pulse forKey:@"press"];
    settle();
}

// onMain runs block on the main thread's run loop and waits for it.
static BOOL onMain(BOOL (^block)(void)) {
    __block BOOL result = NO;
    dispatch_sync(dispatch_get_main_queue(), ^{ result = block(); });
    return result;
}

void cu_cursor_move(double x, double y) {
    if (onMain(^BOOL { return glideTo(CGPointMake(x, y), YES); })) usleep((useconds_t)(arrive * 1e6));
}

void cu_cursor_slide(double x, double y) {
    onMain(^BOOL { return glideTo(CGPointMake(x, y), NO); });
}

void cu_cursor_click(double x, double y) {
    onMain(^BOOL { press(); return YES; });
}

void cu_cursor_run(bool show) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
        if (show) {
            srand48(getpid());
            makeCursor();
            build();
            [NSNotificationCenter.defaultCenter addObserverForName:NSApplicationDidChangeScreenParametersNotification
                                                            object:nil queue:NSOperationQueue.mainQueue
                                                        usingBlock:^(NSNotification *note) { build(); }];
        }
    }
    [NSApp run];
}
