#!/usr/bin/env python
# License: GPLv3 Copyright: 2026, Kovid Goyal <kovid at kovidgoyal.net>

"""
Measure the latency from a key press to its effect being shown on the screen, in
all installed terminals from a fixed set. macOS only.

Key events are posted via the window server to the terminal being measured,
which runs a program that changes the color of a part of the screen for every
key. The screen is captured with ScreenCaptureKit, which reports when every
frame was displayed. So nothing in the terminal needs to be modified and the
results include everything except for the delays in the keyboard and the monitor.

The application running this script needs the Accessibility and Screen Recording
permissions. Do not use the computer while it is running.
"""

import argparse
import json
import os
import platform
import random
import re
import select
import shlex
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import time
import tty
from collections.abc import Callable, Generator, Sequence
from contextlib import contextmanager, suppress
from dataclasses import dataclass, field

BASE = os.path.dirname(os.path.abspath(__file__))
# The redraws per second of the program while keys are pressed
LOADS = {'idle': 0.0, 'redraw': 60.0, 'flood': float('inf')}
LOAD_DESCRIPTIONS = {
    'idle': 'the program only responds to keys',
    'redraw': 'the program also redraws the full screen sixty times a second',
    'flood': 'the program also redraws the full screen as fast as it can',
}
# These must be the same colors as in color_of() in the helper: red, green, blue
KEY_COLORS = 196, 46, 21
BLOCK_LINES, BLOCK_COLUMNS = 4, 40
PROGRAM_TIMEOUT = 600  # seconds

# The native helper {{{
HELPER_SOURCE = r"""
#import <AppKit/AppKit.h>
#import <CoreMedia/CoreMedia.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <mach/mach_time.h>
#include <stdatomic.h>

#define NUM_COLORS 3
#define NUM_CALIBRATION_KEYS 6
#define KEY_TIMEOUT 2.0

static void
fail(NSString *msg) {
    fprintf(stderr, "%s\n", [msg UTF8String]);
    exit(1);
}

static double
ticks_to_seconds(uint64_t t) {
    static mach_timebase_info_data_t tb;
    if (!tb.denom) mach_timebase_info(&tb);
    return (double)t * tb.numer / tb.denom / 1e9;
}

static double now(void) { return ticks_to_seconds(mach_absolute_time()); }

// The index of the color shown for a key, or -1. Allows for color management.
static int
color_of(const uint8_t *bgra) {
    const int r = bgra[2], g = bgra[1], b = bgra[0], m = MAX(r, MAX(g, b));
    if (m < 120) return -1;
    if (r == m && g < m * 6 / 10 && b < m * 6 / 10) return 0;
    if (g == m && r < m * 8 / 10 && b < m * 8 / 10) return 1;
    if (b == m && r < m * 6 / 10 && g < m * 6 / 10) return 2;
    return -1;
}

@interface Watcher : NSObject <SCStreamOutput, SCStreamDelegate> {
    NSCondition *cond;
    // Pixels that have had the correct color after every calibration key
    NSMutableData *matches;
    size_t width, height;
    int current, calibrating_for;
    double current_since;
    bool probing;
    size_t probe_x, probe_y;
}
@property(atomic) unsigned long numFrames;
- (void)calibrateFor:(int)color;
- (NSString *)finishCalibration;
- (double)waitForColor:(int)color after:(double)t;
@end

@implementation Watcher
- (instancetype)init {
    if ((self = [super init])) { cond = [NSCondition new]; current = calibrating_for = -1; }
    return self;
}

- (void)stream:(SCStream *)stream didOutputSampleBuffer:(CMSampleBufferRef)buf ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeScreen || !CMSampleBufferIsValid(buf)) return;
    NSArray *attachments = (__bridge NSArray *)CMSampleBufferGetSampleAttachmentsArray(buf, false);
    NSDictionary *info = attachments.firstObject;
    if ([info[SCStreamFrameInfoStatus] integerValue] != SCFrameStatusComplete) return;
    CVImageBufferRef img = CMSampleBufferGetImageBuffer(buf);
    if (!img) return;
    const double displayed_at = ticks_to_seconds([info[SCStreamFrameInfoDisplayTime] unsignedLongLongValue]);
    CVPixelBufferLockBaseAddress(img, kCVPixelBufferLock_ReadOnly);
    const uint8_t *base = CVPixelBufferGetBaseAddress(img);
    const size_t stride = CVPixelBufferGetBytesPerRow(img);
    [cond lock];
    self.numFrames++;
    width = CVPixelBufferGetWidth(img); height = CVPixelBufferGetHeight(img);
    if (probing) {
        const int c = color_of(base + probe_y * stride + 4 * probe_x);
        if (c != current) { current = c; current_since = displayed_at; [cond broadcast]; }
    } else if (calibrating_for >= 0) {
        if (!matches) { matches = [NSMutableData dataWithLength:width * height]; memset(matches.mutableBytes, 1, width * height); }
    }
    if (!probing) {
        // Keep the colors of the latest frame, encoded in bits above the first
        if (matches) {
            uint8_t *m = matches.mutableBytes;
            for (size_t y = 0; y < height; y++)
                for (size_t x = 0; x < width; x++) {
                    uint8_t *p = m + y * width + x;
                    *p = (*p & 1) | (uint8_t)((color_of(base + y * stride + 4 * x) + 1) << 1);
                }
        }
    }
    [cond unlock];
    CVPixelBufferUnlockBaseAddress(img, kCVPixelBufferLock_ReadOnly);
}

- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error {
    fail([@"Capturing the screen stopped: " stringByAppendingString:error.localizedDescription]);
}

- (void)calibrateFor:(int)color { [cond lock]; calibrating_for = color; [cond unlock]; }

- (void)checkCalibration {
    [cond lock];
    uint8_t *m = matches.mutableBytes;
    for (size_t i = 0; i < matches.length; i++) if ((m[i] >> 1) != calibrating_for + 1) m[i] &= ~1;
    [cond unlock];
}

- (NSString *)finishCalibration {
    NSString *ans = nil;
    [cond lock];
    size_t n = 0, sx = 0, sy = 0;
    const uint8_t *m = matches.bytes;
    for (size_t y = 0; matches && y < height; y++) for (size_t x = 0; x < width; x++) if (m[y * width + x] & 1) { n++; sx += x; sy += y; }
    if (n < 16) ans = @"The effect of key presses was not found on the screen, is the window of the terminal covered?";
    else {
        probe_x = sx / n; probe_y = sy / n;
        if (m[probe_y * width + probe_x] & 1) { probing = true; current = calibrating_for; }
        else ans = @"The parts of the screen that change after key presses are not contiguous";
    }
    [cond unlock];
    return ans;
}

- (double)waitForColor:(int)color after:(double)t {
    double ans = -1;
    NSDate *limit = [NSDate dateWithTimeIntervalSinceNow:KEY_TIMEOUT];
    [cond lock];
    while (!(current == color && current_since >= t)) if (![cond waitUntilDate:limit]) break;
    if (current == color && current_since >= t) ans = current_since;
    [cond unlock];
    return ans;
}
@end

static NSDictionary *
find_window(pid_t pid) {
    NSArray *windows = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID));
    for (NSDictionary *w in windows) { // from front to back
        if ([w[(id)kCGWindowOwnerPID] intValue] != pid || [w[(id)kCGWindowLayer] intValue] != 0) continue;
        CGRect r;
        if (CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)w[(id)kCGWindowBounds], &r) && r.size.width > 100 && r.size.height > 100) return w;
    }
    return nil;
}

static bool
is_frontmost(pid_t pid) {
    // NSWorkspace needs the main run loop to run to notice changes
    CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0, true);
    return NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier == pid;
}

static void
ensure_frontmost(pid_t pid) {
    for (int i = 0; i < 40 && !is_frontmost(pid); i++) {
        if (i % 10 == 0) [[NSRunningApplication runningApplicationWithProcessIdentifier:pid] activateWithOptions:NSApplicationActivateAllWindows];
        CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.05, false);
    }
    if (!is_frontmost(pid)) fail(@"The terminal is not the active application");
}

static double
press_key(CGEventSourceRef source, pid_t pid) {
    CGEventRef down = CGEventCreateKeyboardEvent(source, 38, true), up = CGEventCreateKeyboardEvent(source, 38, false); // the j key
    CGEventSetFlags(down, 0); CGEventSetFlags(up, 0);
    const double ans = now();
    // Unlike CGEventPost() this can never type into another application
    CGEventPostToPid(pid, down);
    usleep(10000);
    CGEventPostToPid(pid, up);
    CFRelease(down); CFRelease(up);
    return ans;
}

static bool
is_screen_locked(void) {
    NSDictionary *d = CFBridgingRelease(CGSessionCopyCurrentDictionary());
    return !d || [d[@"CGSSessionScreenIsLocked"] boolValue];
}

static double
seconds_since_user_input(void) {
    // kCGAnyInputEventType includes the keys posted here, unlike the individual types
    static const CGEventType types[] = {
        kCGEventKeyDown, kCGEventFlagsChanged, kCGEventMouseMoved, kCGEventLeftMouseDown, kCGEventRightMouseDown, kCGEventScrollWheel};
    double ans = INFINITY;
    for (size_t i = 0; i < sizeof(types) / sizeof(types[0]); i++) {
        ans = MIN(ans, CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateHIDSystemState, types[i]));
    }
    return ans;
}

static int
measure(pid_t pid, int num_keys, double min_gap, double max_gap) {
    NSDictionary *w = nil;
    for (int i = 0; i < 100 && !(w = find_window(pid)); i++) usleep(50000);
    if (!w) fail(@"The terminal has no window on the screen");
    ensure_frontmost(pid);
    usleep(500000); // the animation of the window opening
    if (!(w = find_window(pid))) fail(@"The window of the terminal was closed");
    CGRect bounds;
    CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)w[(id)kCGWindowBounds], &bounds);

    __block SCShareableContent *content = nil; __block NSError *error = nil;
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    [SCShareableContent getShareableContentWithCompletionHandler:^(SCShareableContent *c, NSError *e) {
        content = c; error = e;
        dispatch_semaphore_signal(sem);
    }];
    dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
    if (!content) fail([@"Cannot capture the screen: " stringByAppendingString:error.localizedDescription]);
    SCDisplay *display = nil;
    for (SCDisplay *d in content.displays) if (CGRectContainsPoint(d.frame, CGPointMake(CGRectGetMidX(bounds), CGRectGetMidY(bounds)))) display = d;
    if (!display) fail(@"The window of the terminal is not on any display");
    bounds = CGRectIntersection(bounds, display.frame);

    // Capture what is actually on the display rather than the contents of the window
    SCContentFilter *filter = [[SCContentFilter alloc] initWithDisplay:display excludingWindows:@[]];
    SCStreamConfiguration *config = [SCStreamConfiguration new];
    config.sourceRect = CGRectOffset(bounds, -display.frame.origin.x, -display.frame.origin.y);
    config.width = (size_t)(bounds.size.width / 4); config.height = (size_t)(bounds.size.height / 4);
    config.minimumFrameInterval = kCMTimeZero; // every refresh
    config.pixelFormat = kCVPixelFormatType_32BGRA;
    config.showsCursor = NO;
    config.queueDepth = 8;
    Watcher *watcher = [Watcher new];
    SCStream *stream = [[SCStream alloc] initWithFilter:filter configuration:config delegate:watcher];
    dispatch_queue_t queue = dispatch_queue_create("frames", dispatch_queue_attr_make_with_qos_class(DISPATCH_QUEUE_SERIAL, QOS_CLASS_USER_INTERACTIVE, 0));
    if (![stream addStreamOutput:watcher type:SCStreamOutputTypeScreen sampleHandlerQueue:queue error:&error]) fail(error.localizedDescription);
    [stream startCaptureWithCompletionHandler:^(NSError *e) { error = e; dispatch_semaphore_signal(sem); }];
    dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
    if (error) fail([@"Cannot capture the screen: " stringByAppendingString:error.localizedDescription]);

    CGEventSourceRef source = CGEventSourceCreate(kCGEventSourceStatePrivate);
    int key = 0;
    // Find where the color changes
    for (; key < NUM_CALIBRATION_KEYS; key++) {
        [watcher calibrateFor:key % NUM_COLORS];
        press_key(source, pid);
        usleep(400000);
        [watcher checkCalibration];
    }
    NSString *problem = [watcher finishCalibration];
    if (problem) fail(problem);

    const double started_at = now();
    NSMutableArray *latencies = [NSMutableArray array];
    int missed = 0;
    for (int i = 0; i < num_keys; i++, key++) {
        // The gap is random and longer than a refresh, so that keys are pressed at all times during a refresh
        usleep((useconds_t)(1e6 * (min_gap + (max_gap - min_gap) * arc4random_uniform(100000) / 1e5)));
        if (!is_frontmost(pid)) fail(@"Another application became active");
        const double pressed_at = press_key(source, pid), shown_at = [watcher waitForColor:key % NUM_COLORS after:pressed_at];
        if (shown_at < 0) missed++;
        else [latencies addObject:@(1000 * (shown_at - pressed_at))];
    }
    const double duration = now() - started_at;
    CGDisplayModeRef mode = CGDisplayCopyDisplayMode(display.displayID);
    NSDictionary *ans = @{
        @"latencies": latencies, @"missed": @(missed), @"user_was_active": @(seconds_since_user_input() < duration),
        @"refresh_rate": @(CGDisplayModeGetRefreshRate(mode)), @"scale": @((double)CGDisplayModeGetPixelWidth(mode) / CGDisplayModeGetWidth(mode)),
        @"window": @[@(bounds.size.width), @(bounds.size.height)],
    };
    [NSFileHandle.fileHandleWithStandardOutput writeData:[NSJSONSerialization dataWithJSONObject:ans options:0 error:nil]];
    return 0;
}

int
main(int argc, const char **argv) {
    @autoreleasepool {
        [NSApplication sharedApplication]; // connect to the window server
        if (argc == 2 && !strcmp(argv[1], "check")) {
            if (!CGPreflightPostEventAccess()) {
                CGRequestPostEventAccess();
                fail(@"The application running this script needs permission to control the computer, "
                     "see System Settings->Privacy & Security->Accessibility");
            }
            if (!CGPreflightScreenCaptureAccess()) {
                CGRequestScreenCaptureAccess();
                fail(@"The application running this script needs permission to record the screen, "
                     "see System Settings->Privacy & Security->Screen Recording");
            }
            if (is_screen_locked()) fail(@"The screen is locked");
            if (CGDisplayIsAsleep(CGMainDisplayID())) fail(@"The display is asleep");
            return 0;
        }
        if (argc != 5) fail(@"Usage: helper pid num_keys min_gap max_gap");
        return measure(atoi(argv[1]), atoi(argv[2]), atof(argv[3]), atof(argv[4]));
    }
}
"""


def build_helper(tdir: str) -> str:
    src, exe = os.path.join(tdir, 'helper.m'), os.path.join(tdir, 'helper')
    with open(src, 'w') as f:
        f.write(HELPER_SOURCE)
    cmd = ['clang', '-O2', '-Wall', '-fobjc-arc', '-o', exe, src]
    for framework in ('AppKit', 'CoreMedia', 'CoreVideo', 'ScreenCaptureKit'):
        cmd += ['-framework', framework]
    try:
        subprocess.run(cmd, check=True)
    except (OSError, subprocess.CalledProcessError) as e:
        raise SystemExit(f'Failed to build the native helper, are the Xcode command line tools installed? {e}')
    return exe


# }}}


# The program that runs in the terminal {{{


def write_all(data: bytes) -> None:
    m = memoryview(data)
    while m:
        m = m[os.write(sys.stdout.fileno(), m) :]


def run_program(load: str, ready_path: str) -> None:
    columns, lines = os.get_terminal_size()
    if columns < BLOCK_COLUMNS or lines < 2 * BLOCK_LINES:
        raise SystemExit('The terminal is too small')
    signal.alarm(PROGRAM_TIMEOUT)  # in case it is never killed
    redraws_per_second = LOADS[load]
    stdin = sys.stdin.fileno()
    tty.setraw(stdin)
    write_all(b'\x1b[?25l\x1b[2J')
    with open(ready_path + '.tmp', 'w') as f:
        json.dump({'columns': columns, 'lines': lines, 'pid': os.getpid()}, f)
    os.replace(ready_path + '.tmp', ready_path)
    num_keys = num_redraws = 0
    next_redraw_at = time.monotonic()
    while True:
        timeout: float | None = None
        if redraws_per_second:
            timeout = max(0, next_redraw_at - time.monotonic())
        if select.select([stdin], [], [], timeout)[0]:
            data = os.read(stdin, 4096)
            if not data:
                break
            for _ in range(data.count(b'j')):
                color = KEY_COLORS[num_keys % len(KEY_COLORS)]
                num_keys += 1
                block = b''.join(b'\x1b[%d;1H%s' % (y + 1, b' ' * BLOCK_COLUMNS) for y in range(BLOCK_LINES))
                write_all(b'\x1b[48;5;%dm%s\x1b[m' % (color, block))
        elif redraws_per_second:
            now = time.monotonic()
            next_redraw_at = max(next_redraw_at + 1 / redraws_per_second, now - 0.05)
            num_redraws += 1
            # shades of gray so that it cannot be confused with the color for a key
            rows = (
                b'\x1b[%d;1H\x1b[38;5;%dm%s' % (y + 1, 240 + (num_redraws + y) % 14, (b'%06d ' % ((num_redraws + y) % 1000000)) * (columns // 7))
                for y in range(BLOCK_LINES + 1, lines)
            )
            write_all(b''.join(rows) + b'\x1b[m')


# }}}


# Terminal definitions {{{


@dataclass(frozen=True)
class Settings:
    font_family: str
    font_size: float
    columns: int
    lines: int


@dataclass
class Terminal:
    name: str
    # The path to the executable of the terminal, not a wrapper script
    executable: str
    # Build the command line to run cmd in the terminal, given a directory for files
    build_cmd: Callable[[str, list[str], Settings], list[str]]
    version_cmd: list[str] = field(default_factory=list)
    # Applications that cannot be told to ignore the user's settings
    uses_user_settings: bool = False


def write_file(path: str, *lines: str) -> str:
    with open(path, 'w') as f:
        f.write('\n'.join(lines) + '\n')
    return path


def find_app(name: str) -> str:
    for base in ('/Applications', os.path.expanduser('~/Applications'), '/System/Applications/Utilities'):
        q = os.path.join(base, f'{name}.app')
        if os.path.isdir(q):
            return q
    return ''


def app_terminal(
    name: str,
    app_name: str,
    exe_name: str,
    build_cmd: Callable[[str, list[str], Settings], list[str]],
    uses_user_settings: bool = False,
    version_exe: str = '',  # an executable in the app that prints its version with --version, if the bundle version is not usable
) -> Terminal:
    app = find_app(app_name)
    exe = os.path.join(app, 'Contents', 'MacOS', exe_name) if app else ''
    version_cmd = ['/usr/bin/defaults', 'read', os.path.join(app, 'Contents', 'Info'), 'CFBundleShortVersionString'] if app else []
    if app and version_exe:
        version_cmd = [os.path.join(app, 'Contents', 'MacOS', version_exe), '--version']
    return Terminal(name, exe, build_cmd, version_cmd, uses_user_settings)


def kitty_exe() -> str:
    return os.path.join(BASE, 'kitty', 'launcher', 'kitty.app', 'Contents', 'MacOS', 'kitty')


def kitty_cmd(d: str, cmd: list[str], s: Settings) -> list[str]:
    conf = write_file(
        os.path.join(d, 'kitty.conf'),
        f'font_family family="{s.font_family}"',
        f'font_size {s.font_size:g}',
        'remember_window_size no',
        f'initial_window_width {s.columns}c',
        f'initial_window_height {s.lines}c',
    )
    return [kitty_exe(), '--config', conf] + cmd


def alacritty_cmd(d: str, cmd: list[str], s: Settings) -> list[str]:
    conf = write_file(
        os.path.join(d, 'alacritty.toml'),
        '[font]',
        f'size = {float(s.font_size)}',
        f'normal = {{ family = {json.dumps(s.font_family)} }}',
        '[window]',
        f'dimensions = {{ columns = {s.columns}, lines = {s.lines} }}',
    )
    return [os.path.join(find_app('Alacritty'), 'Contents/MacOS/alacritty'), '--config-file', conf, '-e'] + cmd


def wezterm_cmd(d: str, cmd: list[str], s: Settings) -> list[str]:
    conf = write_file(
        os.path.join(d, 'wezterm.lua'),
        'local wezterm = require "wezterm"',
        'local config = wezterm.config_builder()',
        f'config.font = wezterm.font({json.dumps(s.font_family)})',
        f'config.font_size = {float(s.font_size)}',
        f'config.initial_cols = {s.columns}',
        f'config.initial_rows = {s.lines}',
        'return config',
    )
    return [os.path.join(find_app('WezTerm'), 'Contents/MacOS/wezterm-gui'), '--config-file', conf, 'start', '--always-new-process', '--'] + cmd


def ghostty_cmd(d: str, cmd: list[str], s: Settings) -> list[str]:
    conf = write_file(
        os.path.join(d, 'ghostty.conf'),
        f'font-family = {s.font_family}',
        f'font-size = {s.font_size:g}',
        f'window-width = {s.columns}',
        f'window-height = {s.lines}',
        'confirm-close-surface = false',
        'quit-after-last-window-closed = true',
    )
    return ['/usr/bin/open', '-n', '-a', find_app('Ghostty'), '--args', '--config-default-files=false', f'--config-file={conf}', '-e'] + cmd


def command_file(d: str, cmd: list[str], *prefix: str) -> str:
    path = write_file(os.path.join(d, 'latency.command'), '#!/bin/sh', *prefix, f'exec {shlex.join(cmd)}')
    os.chmod(path, 0o700)
    return path


# User defaults for only the new instance, so that it does not restore windows and the windows
# opened here are not restored later. Note that open -F would discard the saved windows of the user.
NO_SAVED_STATE = '-ApplePersistenceIgnoreState', 'YES', '-NSQuitAlwaysKeepsWindows', 'NO'


def terminal_app_cmd(d: str, cmd: list[str], s: Settings) -> list[str]:
    path = command_file(d, cmd, f"printf '\\033[8;{s.lines};{s.columns}t'; sleep 0.5")  # resize the window
    return ['/usr/bin/open', '-n', '-a', find_app('Terminal'), path, '--args', *NO_SAVED_STATE]


def iterm_cmd(d: str, cmd: list[str], s: Settings) -> list[str]:
    # Without a server, which keeps programs running after iTerm2 exits, and without an additional
    # window. The window cannot be resized as iTerm2 asks the user for permission.
    defaults = *NO_SAVED_STATE, '-RunJobsInServers', 'NO', '-OpenNoWindowsAtStartup', 'YES'
    return ['/usr/bin/open', '-n', '-a', find_app('iTerm'), '--args', *defaults, f'--command={command_file(d, cmd)}']


def all_terminals() -> list[Terminal]:
    return [
        Terminal('kitty', kitty_exe(), kitty_cmd, [kitty_exe(), '--version']),
        app_terminal('Terminal.app', 'Terminal', 'Terminal', terminal_app_cmd, True),
        app_terminal('iTerm2', 'iTerm', 'iTerm2', iterm_cmd, True),
        app_terminal('ghostty', 'Ghostty', 'ghostty', ghostty_cmd),
        app_terminal('alacritty', 'Alacritty', 'alacritty', alacritty_cmd),
        # The bundle version of WezTerm is a placeholder
        app_terminal('wezterm', 'WezTerm', 'wezterm-gui', wezterm_cmd, version_exe='wezterm'),
    ]


def terminal_version(t: Terminal) -> str:
    cp = subprocess.run(t.version_cmd, capture_output=True, text=True, timeout=20)
    m = re.search(r'\d[\w.-]*', cp.stdout)
    # WezTerm versions are like 20240203-110809-5046fc22, keep only the date
    return re.sub(r'^(\d{8})-.*', r'\1', m.group()) if m else ''


# }}}


# Running {{{


class MeasurementFailed(Exception):
    pass


@dataclass
class Run:
    latencies: list[float]
    missed: int
    refresh_rate: float
    scale: float
    columns: int
    lines: int


def pids_of(executable: str) -> set[int]:
    executable = os.path.realpath(executable)
    ans = set()
    for line in subprocess.run(['/bin/ps', '-axo', 'pid=,comm='], capture_output=True, text=True, check=True).stdout.splitlines():
        pid, _, exe = line.strip().partition(' ')
        if os.path.realpath(exe.strip()) == executable:
            ans.add(int(pid))
    return ans


def wait_for[T](func: Callable[[], T], timeout: float, what: str) -> T:
    deadline = time.monotonic() + timeout
    while not (ans := func()):
        if time.monotonic() > deadline:
            raise MeasurementFailed(f'Timed out waiting for {what}')
        time.sleep(0.05)
    return ans


@contextmanager
def running_terminal(t: Terminal, tdir: str, load: str, settings: Settings) -> Generator[tuple[int, str]]:
    "Run the program in a new instance of the terminal, yields its process id and the path to the file created when the program is ready"
    ready_path = os.path.join(tdir, 'ready.json')
    env = {k: v for k, v in os.environ.items() if not k.startswith(('KITTY_', 'TERM', 'TMUX', 'ITERM_'))}
    before = pids_of(t.executable)
    cmd = t.build_cmd(tdir, [sys.executable, os.path.abspath(__file__), '--program', load, ready_path], settings)
    with open(os.path.join(tdir, 'terminal.log'), 'wb') as log:
        p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=log, stderr=log, env=env, cwd=tdir)
    pids: set[int] = set()
    try:
        pids = wait_for(lambda: pids_of(t.executable) - before, 20, f'{t.name} to start')
        yield min(pids), ready_path
    finally:
        # Some terminals keep programs running after they exit
        with suppress(OSError, ProcessLookupError), open(ready_path) as f:
            os.kill(json.load(f)['pid'], signal.SIGKILL)
        # only the instances started above
        for sig in (signal.SIGTERM, signal.SIGKILL):
            left = (pids_of(t.executable) - before) & (pids or pids_of(t.executable))
            for pid in left:
                with suppress(ProcessLookupError):
                    os.kill(pid, sig)
            if p.poll() is None:
                with suppress(subprocess.TimeoutExpired):
                    p.wait(3)
            deadline = time.monotonic() + 3
            while left & pids_of(t.executable) and time.monotonic() < deadline:
                time.sleep(0.05)


def measure(helper: str, t: Terminal, load: str, settings: Settings, num_keys: int) -> Run:
    with tempfile.TemporaryDirectory(prefix='kitty-latency-') as tdir, running_terminal(t, tdir, load, settings) as (pid, ready_path):
        wait_for(lambda: os.path.exists(ready_path), 20, f'the program to run in {t.name}')
        with open(ready_path) as f:
            size: dict[str, int] = json.load(f)
        try:
            # keep the display awake
            cp = subprocess.run(
                ['/usr/bin/caffeinate', '-d', helper, str(pid), str(num_keys), '0.09', '0.21'], capture_output=True, text=True, timeout=60 + 3 * num_keys
            )
        except subprocess.TimeoutExpired:
            raise MeasurementFailed('Timed out')
        if cp.returncode != 0:
            raise MeasurementFailed(cp.stderr.strip())
    r = json.loads(cp.stdout)
    if r['user_was_active']:
        raise MeasurementFailed('The keyboard or mouse was used while measuring')
    if r['missed'] > num_keys // 20:
        raise MeasurementFailed(f'{r["missed"]} of {num_keys} key presses were not shown')
    return Run(r['latencies'], r['missed'], r['refresh_rate'], r['scale'], size['columns'], size['lines'])


def measure_with_retries(helper: str, t: Terminal, load: str, settings: Settings, num_keys: int, attempts: int = 3) -> Run | None:
    for attempt in range(attempts):
        try:
            return measure(helper, t, load, settings, num_keys)
        except MeasurementFailed as e:
            print(f'    {t.name}: {load}: {e}', file=sys.stderr)
            time.sleep(2)
    return None


# }}}


# Results {{{


@dataclass
class Result:
    median: float
    percentile_95: float
    lowest_run: float
    highest_run: float
    num_keys: int


def summarize(runs: Sequence[Run]) -> Result:
    # Latency can differ between runs, as terminals can end up drawing at different times with respect to the refresh
    # of the monitor, so the range of the medians of the runs is a better measure of the uncertainty than the spread in a run
    medians = [statistics.median(r.latencies) for r in runs]
    everything = [x for r in runs for x in r.latencies]
    return Result(statistics.median(everything), statistics.quantiles(everything, n=20)[-1], min(medians), max(medians), len(everything))


def rst_table(headers: Sequence[str], rows: Sequence[Sequence[str]]) -> str:
    widths = [max(len(r[i]) for r in (headers, *rows)) for i in range(len(headers))]

    def fmt(r: Sequence[str]) -> str:
        return '  '.join(x.ljust(w) for x, w in zip(r, widths)).rstrip()

    sep = '  '.join('=' * w for w in widths)
    return '\n'.join((sep, fmt(headers), sep, *map(fmt, rows), sep))


def print_results(runs: dict[str, dict[str, list[Run]]], versions: dict[str, str], loads: Sequence[str]) -> None:
    results = {name: {load: summarize(r) for load, r in by_load.items() if r} for name, by_load in runs.items()}
    results = {name: r for name, r in results.items() if r}
    if not results:
        raise SystemExit('No measurements succeeded')

    def average(name: str) -> float:
        r = results[name]
        return statistics.mean(r[load].median if load in r else float('inf') for load in loads)

    names = sorted(results, key=average)
    print('\nLatency in milliseconds, median / 95th percentile, lower is better:\n')
    rows = []
    for name in names:
        cells = (f'{r.median:.0f} / {r.percentile_95:.0f}' if (r := results[name].get(load)) else '-' for load in loads)
        rows.append((f'{name} {versions[name]}'.strip(), *cells))
    print(rst_table(('Terminal', *(x.capitalize() for x in loads)), rows))
    print('\nDetails, the range is of the medians of the individual runs:\n')
    rows = []
    for name in names:
        for load in loads:
            if r := results[name].get(load):
                x = runs[name][load]
                rows.append(
                    (
                        name,
                        load,
                        f'{r.median:.1f}',
                        f'{r.percentile_95:.1f}',
                        f'{r.lowest_run:.1f} - {r.highest_run:.1f}',
                        str(len(x)),
                        str(r.num_keys),
                        str(sum(q.missed for q in x)),
                        f'{x[0].columns}x{x[0].lines}',
                    )
                )
    print(rst_table(('Terminal', 'Load', 'Median', '95%', 'Range', 'Runs', 'Keys', 'Missed', 'Size'), rows))
    for load in loads:
        print(f'{load}: {LOAD_DESCRIPTIONS[load]}')


# }}}


def main() -> None:
    if len(sys.argv) == 4 and sys.argv[1] == '--program':
        run_program(sys.argv[2], sys.argv[3])
        return
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('terminals', nargs='*', help='The terminals to measure, defaults to all installed ones')
    parser.add_argument('--loads', default=','.join(LOADS), help='Comma separated list of what the program does while keys are pressed (default: %(default)s)')
    parser.add_argument('--runs', type=int, default=8, help='The number of times to run each terminal for every load (default: %(default)s)')
    parser.add_argument('--keys', type=int, default=50, help='The number of keys to press in a run (default: %(default)s)')
    parser.add_argument('--font-family', default='Menlo')
    parser.add_argument('--font-size', type=float, default=11)
    # the default size in iTerm2, which cannot be changed from here
    parser.add_argument('--columns', type=int, default=80)
    parser.add_argument('--lines', type=int, default=25)
    parser.add_argument('--json', help='Also write all the individual latencies to this file')
    args = parser.parse_args()
    if sys.platform != 'darwin':
        raise SystemExit('This script works only on macOS')
    if args.runs < 1 or args.keys < 2:
        raise SystemExit('At least one run and two keys are needed')
    loads = args.loads.split(',')
    if unknown := set(loads) - set(LOADS):
        raise SystemExit(f'Unknown loads: {", ".join(unknown)}')
    terminals = [t for t in all_terminals() if os.access(t.executable, os.X_OK)]
    if args.terminals:
        if unknown := set(args.terminals) - {t.name for t in terminals}:
            raise SystemExit(f'Unknown or not installed: {", ".join(unknown)}. Available: {", ".join(t.name for t in terminals)}')
        terminals = [t for t in terminals if t.name in args.terminals]
    if not terminals:
        raise SystemExit('No terminals found, build kitty first')
    if not shutil.which('clang'):
        raise SystemExit('clang is needed, install the Xcode command line tools')
    settings = Settings(args.font_family, args.font_size, args.columns, args.lines)
    versions = {t.name: terminal_version(t) for t in terminals}
    runs: dict[str, dict[str, list[Run]]] = {t.name: {load: [] for load in loads} for t in terminals}
    with tempfile.TemporaryDirectory(prefix='kitty-latency-helper-') as tdir:
        helper = build_helper(tdir)
        if (cp := subprocess.run([helper, 'check'], stderr=subprocess.PIPE, text=True)).returncode != 0:
            raise SystemExit(cp.stderr.strip())
        for t in terminals:
            if t.uses_user_settings:
                print(f'{t.name} is measured with your settings for it', file=sys.stderr)
        for i in range(args.runs):
            # Measure everything in every round, in random order, so that changes in the state of the system affect all terminals equally
            todo = [(t, load) for t in terminals for load in loads]
            random.shuffle(todo)
            for t, load in todo:
                if r := measure_with_retries(helper, t, load, settings, args.keys):
                    runs[t.name][load].append(r)
                    print(f'[{i + 1}/{args.runs}] {t.name}: {load}: {statistics.median(r.latencies):.1f} ms', file=sys.stderr)
    if args.json:
        with open(args.json, 'w') as f:
            json.dump({n: {load: [r.latencies for r in x] for load, x in v.items()} for n, v in runs.items()}, f)
    print_results(runs, versions, loads)
    first = next(r for v in runs.values() for x in v.values() for r in x)
    cpu = subprocess.run(['/usr/sbin/sysctl', '-n', 'machdep.cpu.brand_string'], capture_output=True, text=True).stdout.strip()
    print(f'\nmacOS {platform.mac_ver()[0]} on {cpu}, {first.refresh_rate:.0f} Hz display at {first.scale:g}x')


if __name__ == '__main__':
    main()
