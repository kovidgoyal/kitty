#!/usr/bin/env python
# License: GPLv3 Copyright: 2021, Kovid Goyal <kovid at kovidgoyal.net>


import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from functools import partial

from .base import BaseTest


class TestBuild(BaseTest):
    def test_exe(self) -> None:
        from kitty.constants import kitten_exe, kitty_exe, kitty_slangc_exe, str_version

        exe = kitty_exe()
        self.assertTrue(os.access(exe, os.X_OK))
        self.assertTrue(os.path.isfile(exe))
        self.assertIn('kitty', os.path.basename(exe))
        exe = kitten_exe()
        self.assertTrue(os.access(exe, os.X_OK))
        self.assertTrue(os.path.isfile(exe))
        self.assertIn(str_version, subprocess.check_output([exe, '--version']).decode())
        exe = kitty_slangc_exe()
        self.assertTrue(os.access(exe, os.X_OK), f'slang compiler: {exe} does not exist')

    def test_loading_extensions(self) -> None:
        import kitty.fast_data_types as fdt
        from kittens.transfer import rsync

        del fdt, rsync

    def test_slang_build(self) -> None:
        from kitty.shaders.slang import test_slang_build

        test_slang_build()

    def test_macos_dictation_forwarding(self) -> None:
        from kitty.constants import glfw_path, is_macos

        if not is_macos or not shutil.which('clang'):
            self.skipTest('Dictation smoke test is macOS only and requires clang')
        cocoa_module = glfw_path('cocoa')
        probe = textwrap.dedent("""\
            #import <AppKit/AppKit.h>
            #import <dlfcn.h>
            #import <objc/runtime.h>

            // Use the public API to get a real view without depending on GLFW's private window layout.
            typedef struct GLFWwindow GLFWwindow;
            struct GLFWmonitor;
            struct GLFWLayerShellConfig;
            struct GLFWkeyevent;
            typedef void (*KeyboardCallback)(GLFWwindow *, struct GLFWkeyevent *);
            static int keyboard_events, discards;
            static void (^on_key)(id);
            static BOOL commit_on_discard;

            static void keyboard_event(GLFWwindow *window, struct GLFWkeyevent *event) {
                keyboard_events++;
            }

            static void mark(id view, NSString *text) {
                [view setMarkedText:text selectedRange:NSMakeRange(text.length, 0) replacementRange:NSMakeRange(NSNotFound, 0)];
            }

            static void insert(id view, NSString *text) {
                [view insertText:text replacementRange:NSMakeRange(NSNotFound, 0)];
            }

            static void key(id view, unsigned short code, NSEventModifierFlags mods, NSString *text, void (^response)(id)) {
                on_key = response;
                [view keyDown:[NSEvent keyEventWithType:NSEventTypeKeyDown location:NSZeroPoint modifierFlags:mods
                    timestamp:0 windowNumber:0 context:nil characters:text charactersIgnoringModifiers:text isARepeat:NO keyCode:code]];
                on_key = nil;
            }

            static int start_calls = 0;
            static int stop_calls = 0;
            static id last_sender = nil;

            static void fake_start_dictation(id self, SEL _cmd, id sender) {
                (void)self; (void)_cmd;
                start_calls++;
                last_sender = sender;
            }

            static void fake_stop_dictation(id self, SEL _cmd, id sender) {
                (void)self; (void)_cmd;
                stop_calls++;
                last_sender = sender;
            }

            static void require_true(BOOL condition, const char *message) {
                if (!condition) {
                    fprintf(stderr, "FAIL: %s\\n", message);
                    exit(1);
                }
            }

            int main(void) {
                @autoreleasepool {
                    [NSApplication sharedApplication];
                    void *handle = dlopen(@@COCOA_MODULE@@, RTLD_NOW | RTLD_GLOBAL);
                    require_true(handle != NULL, dlerror());

                    SEL start = NSSelectorFromString(@"startDictation:");
                    SEL stop = NSSelectorFromString(@"stopDictation:");
                    Method start_method = class_getInstanceMethod([NSApplication class], start);
                    Method stop_method = class_getInstanceMethod([NSApplication class], stop);
                    require_true(start_method != NULL, "NSApplication startDictation: missing");
                    require_true(stop_method != NULL, "NSApplication stopDictation: missing");
                    method_setImplementation(start_method, (IMP)fake_start_dictation);
                    method_setImplementation(stop_method, (IMP)fake_stop_dictation);

                    Class view_cls = NSClassFromString(@"GLFWContentView");
                    Class context_cls = NSClassFromString(@"GLFWTextInputContext");
                    require_true(view_cls != Nil, "GLFWContentView class not loaded");
                    require_true(context_cls != Nil, "GLFWTextInputContext class not loaded");

                    int (*init)(int64_t, bool *) = dlsym(handle, "glfwInit");
                    void (*hint)(int, int) = dlsym(handle, "glfwWindowHint");
                    GLFWwindow *(*create)(int, int, const char *, struct GLFWmonitor *, const struct GLFWLayerShellConfig *) =
                        dlsym(handle, "glfwCreateWindow");
                    id (*get_view)(GLFWwindow *) = dlsym(handle, "glfwGetCocoaView");
                    KeyboardCallback (*set_keyboard)(GLFWwindow *, KeyboardCallback) = dlsym(handle, "glfwSetKeyboardCallback");
                    void (*terminate)(void) = dlsym(handle, "glfwTerminate");
                    require_true(init && hint && create && get_view && set_keyboard && terminate, "missing GLFW entry point");
                    bool occlusion;
                    require_true(init(0, &occlusion), "glfwInit failed");
                    hint(0x00020004 /* GLFW_VISIBLE */, 0);
                    GLFWwindow *window = create(120, 80, "IME probe", NULL, NULL);
                    require_true(window != NULL, "could not create hidden GLFW window");
                    id view = get_view(window);
                    require_true([view isKindOfClass:view_cls], "missing GLFW content view");
                    set_keyboard(window, keyboard_event);
                    require_true([view respondsToSelector:start], "GLFWContentView does not expose startDictation:");
                    require_true([view respondsToSelector:stop], "GLFWContentView does not expose stopDictation:");

            #pragma clang diagnostic push
            #pragma clang diagnostic ignored "-Warc-performSelector-leaks"
                    [view performSelector:start withObject:@"menu sender"];
            #pragma clang diagnostic pop
                    require_true(start_calls == 1, "startDictation: action was not forwarded to NSApplication");
                    require_true([(id)last_sender isEqual:@"menu sender"], "startDictation: forwarded wrong sender");

                    [view doCommandBySelector:start];
                    require_true(start_calls == 2, "doCommandBySelector:startDictation: was swallowed");
                    require_true(last_sender == view, "doCommandBySelector:startDictation: should forward self as sender");

                    id context = [view inputContext];
                    require_true(context != nil, "GLFWContentView inputContext missing");
                    require_true([context isKindOfClass:context_cls], "GLFWContentView inputContext has wrong class");
                    [context doCommandBySelector:stop];
                    require_true(stop_calls == 1, "GLFWTextInputContext did not forward stopDictation:");
                    require_true(last_sender == nil, "GLFWTextInputContext should forward nil sender");

                    // Simulate only the IME's responses, including a cancellation during a focus-loss commit.
                    IMP interpret = imp_implementationWithBlock(^(id client, NSArray *events) {
                        if (on_key) on_key(client);
                    });
                    IMP discard = imp_implementationWithBlock(^(id ctx) {
                        discards++;
                        [ctx doCommandBySelector:@selector(cancelOperation:)];
                        if (commit_on_discard) insert([ctx client], @"final");
                    });
                    require_true(class_addMethod(view_cls, @selector(interpretKeyEvents:), interpret, "v@:@"), "cannot simulate key interpretation");
                    require_true(class_addMethod(context_cls, @selector(discardMarkedText), discard, "v@:"), "cannot simulate IME reset");
                    require_true(class_getInstanceVariable(view_cls, "ignore_ime_until") != NULL, "missing ignore_ime_until");
                    SEL cancel = @selector(cancelOperation:);
                    NSString *deadline = @"ignore_ime_until";
                    key(view, 0x35, 0, @"\\x1b", nil);
                    [context doCommandBySelector:cancel];
                    keyboard_events = 0;
                    insert(view, @"🙂");
                    require_true(keyboard_events == 1, "empty Escape blocked Character Viewer");

                    mark(view, @"voice");
                    keyboard_events = 0;
                    key(view, 0x35, 0, @"\\x1b", ^(id v) { insert(v, @"\\x1b"); });
                    require_true(keyboard_events == 1 && !discards, "Escape should clear pre-edit once without resetting the IME");
                    NSNumber *until = [view valueForKey:deadline];
                    keyboard_events = 0;
                    key(view, 0x29, NSEventModifierFlagShift, @":", ^(id v) { insert(v, @":"); });
                    key(view, 0x0d, 0, @"w", ^(id v) { insert(v, @"w"); });
                    require_true(keyboard_events == 2, "typing :w after Escape was blocked");
                    mark(view, @"late");
                    insert(view, @"late");
                    require_true(![view hasMarkedText] && keyboard_events == 2, "typing :w let a late dictation result through");
                    key(view, 0x35, 0, @"\\x1b", nil);
                    require_true([until isEqual:[view valueForKey:deadline]], "late callbacks or empty Escape changed the deadline");
                    [view setValue:@(-1) forKey:deadline];
                    mark(view, @"new");
                    require_true([view hasMarkedText], "input did not resume after expiry");

                    [context doCommandBySelector:cancel];
                    require_true(![view hasMarkedText] && discards == 1, "input context did not cancel the composition");
                    keyboard_events = 0;
                    insert(view, @"late");
                    require_true(!keyboard_events, "explicit cancellation let a late result through");
                    [context doCommandBySelector:start];
                    require_true(start_calls == 3 && last_sender == nil, "input context should start dictation with nil sender");
                    mark(view, @"漢字");
                    require_true([view hasMarkedText], "explicit dictation restart did not lift the filter");
                    key(view, 0x35, 0, @"\\x1b", ^(id v) { [v doCommandBySelector:cancel]; mark(v, @"かんじ"); });
                    require_true([view hasMarkedText] && discards == 1, "Escape discarded the restored Japanese reading");
                    insert(view, @"かんじ");
                    require_true(![view hasMarkedText], "could not commit the restored reading");

                    mark(view, @"간");
                    keyboard_events = 0;
                    key(view, 0x35, 0, @"\\x1b", ^(id v) { insert(v, @"간"); });
                    require_true(keyboard_events == 2, "Escape dropped the Korean syllable or pre-edit clear");
                    mark(view, @"voice");
                    require_true([view hasMarkedText], "syllable commit incorrectly started the filter");
                    key(view, 0x35, 0, @"\\x1b", nil);
                    key(view, 0x33, 0, @"\\x7f", ^(id v) { mark(v, @"edited"); });
                    require_true([view hasMarkedText] && ![[view valueForKey:deadline] longLongValue], "Backspace could not start a new composition");
                    key(view, 0x2f, NSEventModifierFlagCommand, @".", ^(id v) { [v doCommandBySelector:cancel]; });
                    require_true(discards == 1 && [view hasMarkedText], "Cmd+. re-entered the IME");
                    require_true(class_getMethodImplementation(view_cls, cancel) == class_getMethodImplementation([NSView class], cancel),
                                 "the view must inherit cancelOperation:");

                    SEL commit = NSSelectorFromString(@"commitMarkedText"), fallback = NSSelectorFromString(@"sendFocusLossText");
                    require_true([view respondsToSelector:commit] && [view respondsToSelector:fallback], "missing focus-loss handlers");
                    keyboard_events = 0;
                    commit_on_discard = YES;
                    [view performSelector:commit];
                    require_true(keyboard_events == 1, "cancel during discard swallowed a synchronous focus-loss commit");
                    [view performSelector:fallback];
                    require_true(keyboard_events == 1, "focus-loss fallback duplicated a synchronous commit");
                    commit_on_discard = NO;
                    mark(view, @"partial");
                    keyboard_events = 0;
                    [view performSelector:commit];
                    [context doCommandBySelector:cancel];
                    insert(view, @"final");
                    require_true(keyboard_events == 1, "late cancellation swallowed the asynchronous focus-loss commit");
                    [view performSelector:fallback];
                    require_true(keyboard_events == 1, "focus-loss fallback duplicated an asynchronous commit");
                    mark(view, @"draft");
                    keyboard_events = 0;
                    [view performSelector:commit];
                    [view performSelector:fallback];
                    insert(view, @"draft");
                    require_true(keyboard_events == 1, "focus-loss fallback was lost or duplicated");
                    terminate();
                }
                return 0;
            }
        """).replace('@@COCOA_MODULE@@', json.dumps(cocoa_module))
        with tempfile.TemporaryDirectory() as tdir:
            src = os.path.join(tdir, 'dictation_probe.m')
            exe = os.path.join(tdir, 'dictation_probe')
            with open(src, 'w') as f:
                f.write(probe)
            nm = subprocess.run(['nm', '-g', cocoa_module], capture_output=True, text=True)
            asan_flags = ['-fsanitize=address,undefined', '-fno-omit-frame-pointer'] if '__asan_init' in nm.stdout else []
            cp = subprocess.run(['clang', '-framework', 'AppKit'] + asan_flags + [src, '-o', exe], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            self.assertEqual(cp.returncode, 0, cp.stdout)
            cp = subprocess.run([exe], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            self.assertEqual(cp.returncode, 0, cp.stdout)

    def test_glfw_modules(self) -> None:
        from kitty.constants import glfw_path, is_macos

        linux_backends = ['x11']
        if not self.is_ci:
            linux_backends.append('wayland')
        modules = ['cocoa'] if is_macos else linux_backends
        for name in modules:
            path = glfw_path(name)
            self.assertTrue(os.path.isfile(path), f'{path} is not a file')
            self.assertTrue(os.access(path, os.X_OK), f'{path} is not executable')

    def test_gpu_drivers(self) -> None:
        import ctypes
        import glob

        from kitty.constants import gpu_driver_path, is_macos, shaders_dir

        def check(name: str) -> None:
            path = gpu_driver_path(name)
            self.assertTrue(os.path.isfile(path), f'{path} is not a file')
            self.assertTrue(os.access(path, os.X_OK), f'{path} is not executable')
            lib = ctypes.CDLL(path)
            self.assertTrue(hasattr(lib, 'kitty_gpu_driver_load'), f'{path} does not export kitty_gpu_driver_load')

        check('opengl')
        if is_macos:
            check('metal')
            self.assertTrue(glob.glob(os.path.join(shaders_dir, 'msl-*', 'cell.json')), 'The built-in shaders have not been compiled for the Metal GPU driver')
        # The Vulkan driver is built only when the Vulkan headers are available
        if not is_macos and os.path.exists(gpu_driver_path('vulkan')):
            check('vulkan')
            self.assertTrue(
                glob.glob(os.path.join(shaders_dir, 'spirv-*', 'cell.json')), 'The built-in shaders have not been compiled for the Vulkan GPU driver'
            )

    def test_gpu_driver_shaders(self) -> None:
        # The built-in shaders must have been compiled for the shader target of the driver
        from kitty.constants import gpu_driver_path, shaders_dir
        from kitty.fast_data_types import gpu_shader_target, load_gpu_driver

        if not gpu_shader_target():
            load_gpu_driver(gpu_driver_path('opengl'))
        target = gpu_shader_target()
        self.assertTrue(target, 'The GPU driver did not report a shader target')
        q = os.path.join(shaders_dir, target, 'cell.json')
        self.assertTrue(os.path.isfile(q), f'The built-in shaders have not been compiled for the {target} shader target of the GPU driver')

    def test_all_kitten_names(self) -> None:
        from kittens.runner import all_kitten_names

        names = all_kitten_names()
        self.assertIn('diff', names)
        self.assertIn('hints', names)
        self.assertGreater(len(names), 8)

    def test_filesystem_locations(self) -> None:
        from kitty.constants import fonts_dir, local_docs, logo_png_file, shell_integration_dir, terminfo_dir

        zsh = os.path.join(shell_integration_dir, 'zsh')
        self.assertTrue(os.path.isdir(terminfo_dir), f'Terminfo dir: {terminfo_dir}')
        self.assertTrue(os.path.exists(logo_png_file), f'Logo file: {logo_png_file}')
        self.assertTrue(os.path.exists(zsh), f'Shell integration: {zsh}')
        nsfm = os.path.join(fonts_dir, 'SymbolsNerdFontMono-Regular.ttf')
        self.assertTrue(os.path.exists(nsfm), f'Logo file: {nsfm}')

        def is_executable(x):
            mode = os.stat(x).st_mode
            q = stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH
            return mode & q == q

        for x in ('kitty', 'kitten'):
            x = os.path.join(shell_integration_dir, 'ssh', x)
            self.assertTrue(is_executable(x), f'{x} is not executable')
        if getattr(sys, 'frozen', False):
            self.assertTrue(os.path.isdir(local_docs()), f'Local docs: {local_docs()}')

    def test_ca_certificates(self):
        import ssl

        if not getattr(sys, 'frozen', False):
            self.skipTest('CA certificates are only tested on frozen builds')
        c = ssl.create_default_context()
        self.assertGreater(c.cert_store_stats()['x509_ca'], 2)

    def test_docs_url(self):
        from kitty.constants import website_url
        from kitty.utils import docs_url

        def run_tests(p, base, suffix='.html'):
            def t(x, e):
                self.ae(p(x), base + e)

            t('', 'index.html' if suffix == '.html' else '')
            t('conf', f'conf{suffix}')
            t('kittens/ssh#frag', f'kittens/ssh{suffix}#frag')
            t('#ref=confloc', f'conf{suffix}#confloc')
            t('#ref=conf-kitty-fonts', f'conf{suffix}#conf-kitty-fonts')
            t('#ref=conf-kitten-ssh-xxx', f'kittens/ssh{suffix}#conf-kitten-ssh-xxx')
            t('#ref=at_close_tab', f'remote-control{suffix}#at-close-tab')
            t('#ref=at-close-tab', f'remote-control{suffix}#at-close-tab')
            t('#ref=action-copy', f'actions{suffix}#copy')
            t('#ref=doc-/marks', f'marks{suffix}')

        run_tests(partial(docs_url, local_docs_root='/docs'), 'file:///docs/')
        w = website_url()
        run_tests(partial(docs_url, local_docs_root=None), w, '/')
        self.ae(docs_url('#ref=issues-123'), 'https://github.com/kovidgoyal/kitty/issues/123')

    def test_launcher_ensures_stdio(self):
        import subprocess

        from kitty.constants import kitty_exe

        exe = kitty_exe()
        cp = subprocess.run(
            [
                exe,
                '+runpy',
                f"""\
import os, sys
if sys.stdin:
    os.close(sys.stdin.fileno())
if sys.stdout:
    os.close(sys.stdout.fileno())
if sys.stderr:
    os.close(sys.stderr.fileno())
os.execlp({exe!r}, 'kitty', '+runpy', 'import sys; raise SystemExit(1 if sys.stdout is None or sys.stdin is None or sys.stderr is None else 0)')
""",
            ]
        )
        self.assertEqual(cp.returncode, 0)


def main() -> None:
    tests = unittest.defaultTestLoader.loadTestsFromTestCase(TestBuild)
    r = unittest.TextTestRunner(verbosity=4)
    result = r.run(tests)
    if result.errors or result.failures:
        raise SystemExit(1)
