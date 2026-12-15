#import <AppKit/AppKit.h>
#import <AVFoundation/AVFoundation.h>
#import <ApplicationServices/ApplicationServices.h>

#include "native.h"
#include "_cgo_export.h"

// AppKit and the audio graph are managed on the main thread.
static NSPanel *panel;
static NSTextField *stateLabel;
static NSButton *stopButton;
static NSTimer *statusTimer;
static NSPanel *highlight;
static CFMachPortRef eventTap;
static AVAudioEngine *engine;
static AVAudioPlayerNode *player;
static AVAudioFormat *playFormat;
static BOOL capturing;
static NSUInteger queuedFrames;
static NSUInteger playbackGeneration;

static void stopPlayback(void) {
    playbackGeneration++;
    queuedFrames = 0;
    [player stop];
}

static void stopAudio(void) {
    stopPlayback();
    if (capturing) [engine.inputNode removeTapOnBus:0];
    capturing = NO;
    [engine stop];
    player = nil;
    playFormat = nil;
    engine = nil;
}

static void closeTap(void) {
    if (eventTap != NULL) {
        CFMachPortInvalidate(eventTap);
        CFRelease(eventTap);
        eventTap = NULL;
    }
}

static void updatePanel(void) {
    NSArray<NSString *> *states = @[@"Listening", @"Acting", @"Paused", @"Done"];
    int state = cuLiveState();
    stateLabel.stringValue = states[state];
    stopButton.enabled = state != 3;
    if (state == 3) {
        [statusTimer invalidate];
        statusTimer = nil;
        closeTap();
        stopAudio();
        [highlight orderOut:nil];
        highlight = nil;
    }
}

@interface LiveStopButton : NSButton
@end
@implementation LiveStopButton
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }
@end

@interface LivePanelActions : NSObject
- (void)stop:(id)sender;
@end
@implementation LivePanelActions
- (void)stop:(id)sender {
    cuLiveInput(2, 0, 0, false);
    updatePanel();
}
@end

static LivePanelActions *panelActions;

static NSPanel *floatingPanel(NSRect frame) {
    NSPanel *window = [[NSPanel alloc] initWithContentRect:frame
                                                styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
                                                  backing:NSBackingStoreBuffered defer:NO];
    window.level = NSFloatingWindowLevel;
    window.hidesOnDeactivate = NO;
    window.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary;
    return window;
}

static void showPanel(void) {
    NSRect screen = NSScreen.screens.firstObject.visibleFrame;
    panel = floatingPanel(NSMakeRect(NSMidX(screen) - 76, NSMaxY(screen) - 46, 152, 38));
    panel.backgroundColor = NSColor.windowBackgroundColor;
    panel.hasShadow = YES;
    stateLabel = [NSTextField labelWithString:@"Listening"];
    stateLabel.frame = NSMakeRect(12, 10, 75, 18);
    [panel.contentView addSubview:stateLabel];
    panelActions = [LivePanelActions new];
    stopButton = [[LiveStopButton alloc] initWithFrame:NSMakeRect(83, 6, 62, 26)];
    stopButton.title = @"Stop";
    stopButton.bezelStyle = NSBezelStyleRounded;
    stopButton.target = panelActions;
    stopButton.action = @selector(stop:);
    [panel.contentView addSubview:stopButton];
    [panel orderFrontRegardless];
    statusTimer = [NSTimer timerWithTimeInterval:0.05 repeats:YES block:^(NSTimer *timer) { updatePanel(); }];
    [NSRunLoop.mainRunLoop addTimer:statusTimer forMode:NSRunLoopCommonModes];
}

static CGEventRef observeInput(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *context) {
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        CGEventTapEnable(eventTap, true);
        return event;
    }
    int64_t pid = CGEventGetIntegerValueField(event, kCGEventSourceUnixProcessID);
    int64_t tag = CGEventGetIntegerValueField(event, kCGEventSourceUserData);
    if (type != kCGEventKeyDown) {
        cuLiveInput(0, pid, tag, false);
    } else if (CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode) == 53) {
        bool repeat = CGEventGetIntegerValueField(event, kCGKeyboardEventAutorepeat) != 0;
        cuLiveInput(1, pid, tag, repeat);
    }
    return event;
}

static bool openTap(void) {
    CGEventMask mask = CGEventMaskBit(kCGEventKeyDown) | CGEventMaskBit(kCGEventMouseMoved) |
        CGEventMaskBit(kCGEventLeftMouseDown) | CGEventMaskBit(kCGEventLeftMouseUp) |
        CGEventMaskBit(kCGEventRightMouseDown) | CGEventMaskBit(kCGEventRightMouseUp) |
        CGEventMaskBit(kCGEventOtherMouseDown) | CGEventMaskBit(kCGEventOtherMouseUp) |
        CGEventMaskBit(kCGEventLeftMouseDragged) | CGEventMaskBit(kCGEventRightMouseDragged) |
        CGEventMaskBit(kCGEventOtherMouseDragged) | CGEventMaskBit(kCGEventScrollWheel);
    eventTap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap, kCGEventTapOptionListenOnly,
                                mask, observeInput, NULL);
    if (eventTap == NULL) return false;
    CFRunLoopSourceRef source = CFMachPortCreateRunLoopSource(NULL, eventTap, 0);
    CFRunLoopAddSource(CFRunLoopGetMain(), source, kCFRunLoopCommonModes);
    CFRelease(source);
    return true;
}

static const char *startAudio(bool mic, bool voice) {
    if (!mic && !voice) return NULL;
    if (mic) {
        AVAuthorizationStatus permission = [AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio];
        if (permission == AVAuthorizationStatusNotDetermined) {
            [AVCaptureDevice requestAccessForMediaType:AVMediaTypeAudio completionHandler:^(BOOL granted) {}];
        }
        if (permission != AVAuthorizationStatusAuthorized) {
            return "Allow Microphone access for Mac Tools in System Settings, then restart live mode";
        }
    }
    engine = [AVAudioEngine new];
    if (mic) {
        AVAudioInputNode *input = engine.inputNode;
        // Voice Processing I/O cancels speaker echo against the default output.
        if (voice && ![input setVoiceProcessingEnabled:YES error:nil]) {
            return "macOS could not enable voice processing for microphone and speaker";
        }
        AVAudioFormat *source = [input outputFormatForBus:0];
        if (source.sampleRate == 0 || source.channelCount == 0) return "No default microphone input";
        AVAudioFormat *pcm = [[AVAudioFormat alloc] initWithCommonFormat:AVAudioPCMFormatInt16
                                                             sampleRate:16000 channels:1 interleaved:YES];
        AVAudioConverter *converter = [[AVAudioConverter alloc] initFromFormat:source toFormat:pcm];
        if (!converter) return "macOS could not convert microphone audio to 16 kHz PCM";
        [input installTapOnBus:0 bufferSize:480 format:source block:^(AVAudioPCMBuffer *buffer, AVAudioTime *when) {
            @autoreleasepool {
                AVAudioFrameCount capacity = (AVAudioFrameCount)ceil(buffer.frameLength * 16000.0 / source.sampleRate) + 32;
                AVAudioPCMBuffer *converted = [[AVAudioPCMBuffer alloc] initWithPCMFormat:pcm frameCapacity:capacity];
                __block BOOL supplied = NO;
                [converter convertToBuffer:converted error:nil
                         withInputFromBlock:^AVAudioBuffer *(AVAudioPacketCount requested, AVAudioConverterInputStatus *status) {
                    *status = supplied ? AVAudioConverterInputStatus_NoDataNow : AVAudioConverterInputStatus_HaveData;
                    if (supplied) return nil;
                    supplied = YES;
                    return buffer;
                }];
                if (converted.frameLength > 0) {
                    cuLivePCM((unsigned char *)converted.int16ChannelData[0], (int)converted.frameLength * 2);
                }
            }
        }];
        capturing = YES;
    }
    if (voice) {
        player = [AVAudioPlayerNode new];
        playFormat = [[AVAudioFormat alloc] initStandardFormatWithSampleRate:24000 channels:1];
        [engine attachNode:player];
        [engine connect:player to:engine.mainMixerNode format:playFormat];
    }
    if (![engine startAndReturnError:nil]) return "macOS could not start the live audio engine";
    return NULL;
}

const char *cu_live_start(bool mic, bool voice) {
    __block const char *failure = NULL;
    dispatch_sync(dispatch_get_main_queue(), ^{
        if (!CGPreflightListenEventAccess() || !openTap()) {
            CGRequestListenEventAccess();
            failure = "Allow Input Monitoring for Mac Tools in System Settings, then restart live mode";
            return;
        }
        failure = startAudio(mic, voice);
        if (failure) {
            stopAudio();
            closeTap();
            return;
        }
        showPanel();
    });
    return failure;
}

bool cu_live_play(const unsigned char *data, int length) {
    __block bool ok = true;
    dispatch_sync(dispatch_get_main_queue(), ^{
        if (length == 0) {
            stopPlayback();
            return;
        }
        if (cuLiveState() == 3) return;
        if (!player || !engine.isRunning || queuedFrames + length / 2 > 24000 * 30) {
            ok = false;
            return;
        }
        AVAudioPCMBuffer *buffer = [[AVAudioPCMBuffer alloc] initWithPCMFormat:playFormat frameCapacity:length / 2];
        buffer.frameLength = length / 2;
        float *samples = buffer.floatChannelData[0];
        for (AVAudioFrameCount i = 0; i < buffer.frameLength; i++) {
            int16_t sample = (int16_t)((uint16_t)data[2 * i] | ((uint16_t)data[2 * i + 1] << 8));
            samples[i] = sample / 32768.0f;
        }
        NSUInteger frames = buffer.frameLength;
        NSUInteger generation = playbackGeneration;
        queuedFrames += frames;
        [player scheduleBuffer:buffer completionCallbackType:AVAudioPlayerNodeCompletionDataPlayedBack
             completionHandler:^(AVAudioPlayerNodeCompletionCallbackType type) {
            dispatch_async(dispatch_get_main_queue(), ^{
                if (generation == playbackGeneration) queuedFrames -= frames;
            });
        }];
        if (!player.isPlaying) [player play];
    });
    return ok;
}

bool cu_live_playing(void) {
    __block bool playing;
    dispatch_sync(dispatch_get_main_queue(), ^{ playing = queuedFrames != 0; });
    return playing;
}

void cu_live_finish(void) {
    dispatch_sync(dispatch_get_main_queue(), ^{ updatePanel(); });
}

void cu_live_highlight(double x, double y, double w, double h, const char *label) {
    dispatch_sync(dispatch_get_main_queue(), ^{
        if (!cuLiveAllowsInput()) return;
        [highlight orderOut:nil];
        NSRect screen = NSScreen.screens.firstObject.frame;
        NSPanel *window = floatingPanel(NSMakeRect(x, NSMaxY(screen) - y - h, w, h));
        window.ignoresMouseEvents = YES;
        window.opaque = NO;
        window.backgroundColor = NSColor.clearColor;
        NSView *view = window.contentView;
        view.wantsLayer = YES;
        view.layer.borderWidth = 3;
        view.layer.borderColor = NSColor.systemOrangeColor.CGColor;
        NSTextField *caption = [NSTextField labelWithString:[NSString stringWithUTF8String:label] ?: @""];
        caption.backgroundColor = NSColor.windowBackgroundColor;
        caption.drawsBackground = YES;
        caption.lineBreakMode = NSLineBreakByTruncatingTail;
        caption.frame = NSMakeRect(4, MAX(0, h - 21), MAX(0, w - 8), 17);
        [view addSubview:caption];
        highlight = window;
        [window orderFrontRegardless];
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
            [window orderOut:nil];
            if (highlight == window) highlight = nil;
        });
    });
}
