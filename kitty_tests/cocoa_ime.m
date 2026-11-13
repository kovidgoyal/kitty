// License: GPLv3 Copyright: 2026, kitty contributors
// Exercise the loaded Cocoa backend, replacing only input-method responses and
// the terminal keyboard callback. No source extraction or OS input injection.
#include "glfw/internal.h"
#import <AppKit/AppKit.h>
#import <objc/message.h>
#import <objc/runtime.h>
#include <dlfcn.h>

static const NSRange empty_range = {NSNotFound, 0};
static Class view_class, context_class;
static NSMutableString *delivered;
static NSString *response_text;
static int response_mode, discard_mode, discards, clears, checks, failures;
static int start_calls, stop_calls;
static id last_sender;

@interface TestKeyWindow : NSObject
@end
@implementation TestKeyWindow
- (BOOL)isKeyWindow {
    return YES;
}
@end

static void
call(id object, const char *name) {
    ((void (*)(id, SEL))objc_msgSend)(object, sel_registerName(name));
}

static void
send_command(id object, SEL selector) {
    ((void (*)(id, SEL, SEL))objc_msgSend)(object, sel_registerName("doCommandBySelector:"), selector);
}

static void
compose(id view, NSString *text) {
    [view setMarkedText:text selectedRange:NSMakeRange(text.length, 0) replacementRange:empty_range];
}

static void
insert(id view, NSString *text) {
    [view insertText:text replacementRange:empty_range];
}

static void
keyboard(GLFWwindow *window, GLFWkeyevent *event) {
    if (event->ime_state == GLFW_IME_PREEDIT_CHANGED) {
        if (!event->text || !event->text[0]) clears++;
    } else if (event->text && event->text[0]) {
        [delivered appendString:@(event->text)];
    }
}

static void
interpret(id self, SEL command, NSArray *events) {
    if (response_mode == 1) compose(self, response_text);
    else if (response_mode == 2) insert(self, response_text);
    else if (response_mode == 3) {
        [self doCommandBySelector:@selector(cancelOperation:)];
        compose(self, response_text);
    }
}

static NSString *
selected_source(id self, SEL command) {
    return @"kitty.ime.test";
}
static BOOL
handle_event(id self, SEL command, NSEvent *event) {
    if (response_mode == 4) compose([self client], @"");
    return YES;
}
static void
invalidate_coordinates(id self, SEL command) {}

static void
discard(id self, SEL command) {
    discards++;
    id client = [self client];
    if (discard_mode == 1) insert(client, @"final");
    else [client unmarkText];
}

static void
fake_start(id self, SEL command, id sender) {
    start_calls++;
    last_sender = sender;
}
static void
fake_stop(id self, SEL command, id sender) {
    stop_calls++;
    last_sender = sender;
}

static void
check(BOOL ok, const char *name) {
    checks++;
    if (!ok) {
        failures++;
        fprintf(stderr, "FAIL: %s\n", name);
    }
}

static id
fresh(_GLFWwindow **window) {
    *window = calloc(1, sizeof(_GLFWwindow));
    (*window)->callbacks.keyboard = keyboard;
    id view = ((id (*)(id, SEL, void *))objc_msgSend)([view_class alloc], sel_registerName("initWithGlfwWindow:"), *window);
    (*window)->ns.view = view;
    Ivar context_ivar = class_getInstanceVariable(view_class, "input_context");
    id old_context = object_getIvar(view, context_ivar);
    id context = [[context_class alloc] initWithClient:view];
    object_setIvar(view, context_ivar, context);
    [old_context release];
    Ivar source_ivar = class_getInstanceVariable(view_class, "input_source_at_last_key_event");
    object_setIvar(view, source_ivar, [@"kitty.ime.test" retain]);
    [delivered setString:@""];
    response_mode = discard_mode = discards = clears = 0;
    response_text = @"";
    return view;
}

static void
cleanup(id view, _GLFWwindow *window) {
    call(view, "removeGLFWWindow");
    [NSObject cancelPreviousPerformRequestsWithTarget:view];
    [view release];
    free(window);
}

static void
key(id view, unsigned short code, NSUInteger flags) {
    NSEvent *event = [NSEvent keyEventWithType:NSEventTypeKeyDown
                                      location:NSZeroPoint
                                 modifierFlags:flags
                                     timestamp:0
                                  windowNumber:0
                                       context:nil
                                    characters:code == 0x35 ? @"\x1b" : @"a"
                   charactersIgnoringModifiers:@"a"
                                     isARepeat:NO
                                       keyCode:code];
    [view keyDown:event];
}

static void
option(id view) {
    NSEvent *event = [NSEvent keyEventWithType:NSEventTypeFlagsChanged
                                      location:NSZeroPoint
                                 modifierFlags:NSEventModifierFlagOption | NX_DEVICERALTKEYMASK
                                     timestamp:0
                                  windowNumber:0
                                       context:nil
                                    characters:@""
                   charactersIgnoringModifiers:@""
                                     isARepeat:NO
                                       keyCode:0x3d];
    [view flagsChanged:event];
}

int
main(int argc, char **argv) {
    if (argc != 2) return 2;
    @autoreleasepool {
        [NSApplication sharedApplication];
        void *backend = dlopen(argv[1], RTLD_NOW | RTLD_GLOBAL);
        if (!backend) {
            fprintf(stderr, "%s\n", dlerror());
            return 2;
        }
        int (*initialize)(monotonic_t, bool *) = dlsym(backend, "glfwInit");
        void (*terminate)(void) = dlsym(backend, "glfwTerminate");
        bool supports_window_occlusion;
        if (!initialize || !terminate || !initialize(0, &supports_window_occlusion)) return 2;
        Class original_view = NSClassFromString(@"GLFWContentView");
        Class original_context = NSClassFromString(@"GLFWTextInputContext");
        if (!original_view || !original_context) return 2;
        view_class = objc_allocateClassPair(original_view, "KittyIMEProbeView", 0);
        class_addMethod(view_class, @selector(interpretKeyEvents:), (IMP)interpret, "v@:@");
        objc_registerClassPair(view_class);
        context_class = objc_allocateClassPair(original_context, "KittyIMEProbeContext", 0);
        class_addMethod(context_class, @selector(selectedKeyboardInputSource), (IMP)selected_source, "@@:");
        class_addMethod(context_class, @selector(handleEvent:), (IMP)handle_event, "B@:@");
        class_addMethod(context_class, @selector(discardMarkedText), (IMP)discard, "v@:");
        class_addMethod(context_class, @selector(invalidateCharacterCoordinates), (IMP)invalidate_coordinates, "v@:");
        objc_registerClassPair(context_class);
        delivered = [[NSMutableString alloc] init];
        _GLFWwindow *window;
        id view = fresh(&window);

        key(view, 0x35, 0);
        insert(view, @"🙂");
        check([delivered isEqualToString:@"🙂"], "empty Escape must allow immediate Character Viewer insertion");
        cleanup(view, window);

        view = fresh(&window);
        [view doCommandBySelector:@selector(cancelOperation:)];
        insert(view, @"accessibility");
        check([delivered isEqualToString:@"accessibility"], "empty explicit cancellation must allow accessibility insertion");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        check(discards == 0, "Escape must reach the IME without a premature discard");
        check(clears == 1, "Escape must send only one preedit clear notification");
        compose(view, @"voice");
        check(![view hasMarkedText], "late preedit after Escape must stay cleared");
        [NSThread sleepForTimeInterval:0.6];
        insert(view, @"voice");
        check(delivered.length == 0, "late dictation result after 600ms must be ignored");
        [NSThread sleepForTimeInterval:1.5];
        compose(view, @"new voice");
        insert(view, @"new voice");
        check([delivered isEqualToString:@"new voice"], "dictation without a start selector must resume after timeout");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        [NSThread sleepForTimeInterval:1.2];
        compose(view, @"late");
        insert(view, @"late");
        [NSThread sleepForTimeInterval:0.9];
        insert(view, @"after timeout");
        check([delivered isEqualToString:@"after timeout"], "late callbacks must not extend the cancellation window");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        [NSThread sleepForTimeInterval:1.2];
        key(view, 0x35, 0);
        [NSThread sleepForTimeInterval:0.9];
        insert(view, @"after timeout");
        check([delivered isEqualToString:@"after timeout"], "empty repeated Escape must not extend the cancellation window");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"変換");
        response_mode = 3;
        response_text = @"かな";
        key(view, 0x35, 0);
        check([view hasMarkedText], "Japanese Escape must retain the returned kana reading");
        check(discards == 0, "Japanese Escape must not reset the input method");
        insert(view, @"かな");
        check([delivered isEqualToString:@"かな"], "returned Japanese reading must remain committable");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"한");
        response_mode = 2;
        response_text = @"한";
        key(view, 0x35, 0);
        check([delivered isEqualToString:@"한"], "Korean Escape must retain the synchronous syllable commit");
        insert(view, @"🙂");
        check([delivered isEqualToString:@"한🙂"], "Korean syllable commit must not arm the late-result filter");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        response_mode = 2;
        response_text = @"\x1b";
        key(view, 0x35, 0);
        insert(view, @"voice");
        check(![delivered containsString:@"voice"], "Escape control text must not count as an IME commit");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        response_mode = 1;
        response_text = @"new";
        key(view, 0, 0);
        response_mode = 0;
        insert(view, @"new");
        check([delivered isEqualToString:@"new"], "fresh keyboard input must resume without waiting for timeout");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        option(view);
        insert(view, @"voice");
        check(delivered.length == 0, "pressing Option alone must not reopen a cancelled composition");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        response_mode = 4;
        option(view);
        insert(view, @"voice");
        check(delivered.length == 0, "an empty modifier-driven preedit update must not reopen cancelled input");
        cleanup(view, window);

        SEL start = NSSelectorFromString(@"startDictation:"), stop = NSSelectorFromString(@"stopDictation:");
        Method start_method = class_getInstanceMethod([NSApplication class], start);
        Method stop_method = class_getInstanceMethod([NSApplication class], stop);
        if (!start_method || !stop_method) {
            fprintf(stderr, "Missing dictation forwarding methods\n");
            return 2;
        }
        IMP old_start = method_setImplementation(start_method, (IMP)fake_start);
        IMP old_stop = method_setImplementation(stop_method, (IMP)fake_stop);
        view = fresh(&window);
        compose(view, @"voice");
        key(view, 0x35, 0);
        send_command([view inputContext], start);
        insert(view, @"new dictation");
        check([delivered isEqualToString:@"new dictation"], "explicit dictation restart must resume immediately");
        check(start_calls == 1 && last_sender == nil, "input-context dictation start must preserve a nil sender");
        send_command([view inputContext], stop);
        check(stop_calls == 1 && last_sender == nil, "input-context dictation stop must preserve a nil sender");
        ((void (*)(id, SEL, id))objc_msgSend)(view, start, @"menu sender");
        check(start_calls == 2 && [last_sender isEqual:@"menu sender"], "view dictation start must preserve its sender");
        cleanup(view, window);
        method_setImplementation(start_method, old_start);
        method_setImplementation(stop_method, old_stop);

        view = fresh(&window);
        compose(view, @"nihao");
        response_mode = 1;
        response_text = @"niha";
        key(view, 0x33, 0);
        check([view hasMarkedText] && delivered.length == 0, "Backspace must continue composition editing");
        insert(view, @"niha");
        check([delivered isEqualToString:@"niha"], "edited composition must remain committable");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"nihao");
        response_mode = 1;
        response_text = @"niha";
        key(view, 0x04, NSEventModifierFlagControl);
        check([view hasMarkedText] && delivered.length == 0, "Ctrl+H must continue composition editing");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        id key_window = [[TestKeyWindow alloc] init];
        window->ns.object = key_window;
        ((void (*)(id, SEL, GLFWIMEUpdateType, bool))objc_msgSend)(view, sel_registerName("updateIMEStateFor:focused:"), GLFW_IME_UPDATE_FOCUS, false);
        insert(view, @"voice");
        check(delivered.length == 0, "internal focus changes must ignore the cancelled result briefly");
        cleanup(view, window);
        [key_window release];

        view = fresh(&window);
        compose(view, @"draft");
        call(view, "commitMarkedText");
        call(view, "sendFocusLossText");
        check([delivered isEqualToString:@"draft"], "upstream focus-loss fallback must still commit");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"draft");
        call(view, "commitMarkedText");
        insert(view, @"final");
        call(view, "sendFocusLossText");
        check([delivered isEqualToString:@"final"], "upstream focus-loss recovery must prefer a final IME result");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"draft");
        discard_mode = 1;
        call(view, "commitMarkedText");
        check([delivered isEqualToString:@"final"], "upstream focus-loss recovery must retain synchronous final results");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"voice");
        [view doCommandBySelector:@selector(cancelOperation:)];
        insert(view, @"voice");
        check(delivered.length == 0, "explicit cancellation must block the cancelled result");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"draft");
        call(view, "commitMarkedText");
        [view doCommandBySelector:@selector(cancelOperation:)];
        call(view, "sendFocusLossText");
        check(delivered.length == 0, "explicit cancellation must clear pending focus-loss recovery");
        cleanup(view, window);

        view = fresh(&window);
        compose(view, @"draft");
        call(view, "removeGLFWWindow");
        insert(view, @"late");
        compose(view, @"late");
        check(delivered.length == 0, "callbacks after window removal must not commit");
        cleanup(view, window);
        [delivered release];
        terminate();
        printf("{\"checks\":%d,\"failures\":%d}\n", checks, failures);
        return failures ? 1 : 0;
    }
}
