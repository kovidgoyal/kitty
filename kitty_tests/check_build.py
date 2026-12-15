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
            #import <objc/message.h>

            static NSMutableString *committed;
            static NSString *commit_on_discard;
            static BOOL marked_on_discard;

            @interface NSView (IMEProbe)
            - (bool)hasAsyncPreedit;
            - (void)prepareIMEForKey:(unsigned int)keycode mods:(int)mods processText:(bool)process_text hadAsyncPreedit:(bool)async_preedit;
            - (void)interpretIMEKeyEvent:(NSEvent *)event hadAsyncPreedit:(bool)async_preedit;
            @end

            static void capture_commit(id self, SEL _cmd, const char *text) {
                (void)self; (void)_cmd;
                [committed appendString:@(text)];
            }

            static void mark(id view, NSString *text) {
                [view setMarkedText:text selectedRange:NSMakeRange(text.length, 0) replacementRange:NSMakeRange(NSNotFound, 0)];
            }

            static NSString *preedit(id<NSTextInputClient> view) {
                return [view attributedSubstringForProposedRange:view.markedRange actualRange:NULL].string;
            }

            static void insert(id view, NSString *text) {
                [view insertText:text replacementRange:NSMakeRange(NSNotFound, 0)];
            }

            static void discard(id context, SEL _cmd) {
                (void)_cmd;
                id client = [context client];
                marked_on_discard = [client hasMarkedText];
                [context doCommandBySelector:@selector(cancelOperation:)];
                if (commit_on_discard) insert(client, commit_on_discard);
            }

            static void interpret(id view, SEL _cmd, NSArray<NSEvent *> *events) {
                (void)_cmd;
                NSEvent *event = events.firstObject;
                if (event.keyCode == 0) mark(view, event.characters);
                else insert(view, event.characters);
            }

            // Mirror the IME steps of keyDown: without a GLFW window or keyboard layout.
            static void key_with(id view, unsigned short code, NSString *text, bool process_text) {
                NSEvent *event = [NSEvent keyEventWithType:NSEventTypeKeyDown location:NSZeroPoint modifierFlags:0
                    timestamp:0 windowNumber:0 context:nil characters:text charactersIgnoringModifiers:text isARepeat:NO keyCode:code];
                bool async_preedit = [view hasAsyncPreedit];
                [view prepareIMEForKey:code mods:0 processText:process_text hadAsyncPreedit:async_preedit];
                if (process_text) [view interpretIMEKeyEvent:event hadAsyncPreedit:async_preedit];
            }

            static void key(id view, unsigned short code, NSString *text) { key_with(view, code, text, true); }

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

                    SEL init_with_glfw_window = NSSelectorFromString(@"initWithGlfwWindow:");
                    id view = ((id (*)(id, SEL, void *)) objc_msgSend)([view_cls alloc], init_with_glfw_window, NULL);
                    require_true(view != nil, "GLFWContentView initWithGlfwWindow: failed");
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

                    // Capture text at the point where it would be sent to GLFW, without creating a window.
                    Method send = class_getInstanceMethod(view_cls, NSSelectorFromString(@"sendIMECommit:"));
                    require_true(send != NULL, "missing sendIMECommit:");
                    method_setImplementation(send, (IMP)capture_commit);
                    require_true(class_addMethod(context_cls, @selector(discardMarkedText), (IMP)discard, "v@:"), "cannot simulate IME reset");
                    require_true(class_addMethod(view_cls, @selector(interpretKeyEvents:), (IMP)interpret, "v@:@"), "cannot simulate IME keys");
                    require_true(class_getInstanceVariable(view_cls, "ignore_ime_until") != NULL, "missing ignore_ime_until");
                    committed = [NSMutableString string];
                    SEL cancel = @selector(cancelOperation:);
                    [context doCommandBySelector:cancel];
                    key(view, 0x35, @"\\x1b");
                    insert(view, @"🙂");
                    require_true([committed isEqualToString:@"🙂"], "empty cancellation blocked Character Viewer");

                    mark(view, @"voice");
                    require_true([preedit(view) isEqualToString:@"voice"], "missing dictation pre-edit");
                    commit_on_discard = @"cancelled";
                    [context doCommandBySelector:cancel];
                    mark(view, @"late");
                    require_true(![view hasMarkedText], "cancelled dictation pre-edit reappeared");
                    insert(view, @"late");
                    require_true([committed isEqualToString:@"🙂"], "cancelled dictation was committed");
                    [view setValue:@(-1) forKey:@"ignore_ime_until"];
                    mark(view, @"new");
                    require_true([preedit(view) isEqualToString:@"new"], "input did not resume after expiry");
                    [context doCommandBySelector:cancel];
                    [context doCommandBySelector:start];
                    require_true(start_calls == 3 && last_sender == nil, "input context should start dictation with nil sender");
                    mark(view, @"draft");
                    require_true([preedit(view) isEqualToString:@"draft"], "dictation restart did not lift the filter");
                    [committed setString:@""];
                    commit_on_discard = @"final";
                    [view performSelector:NSSelectorFromString(@"commitMarkedText")];
                    require_true([committed isEqualToString:@"final"], "cancel during reset swallowed the focus-loss commit");

                    [committed setString:@""];
                    mark(view, @"voice");
                    key(view, 0x35, @"\\x1b");
                    key(view, 0x26, @"j");
                    require_true([committed isEqualToString:@"j"], "typing during cancellation did not commit immediately");
                    mark(view, @"late");
                    insert(view, @"late");
                    require_true(![view hasMarkedText] && [committed isEqualToString:@"j"], "typing after Escape let dictation through");

                    // Escape consumed by kitty (e.g. a shortcut) never reaches the IME.
                    [view setValue:@(-1) forKey:@"ignore_ime_until"];
                    [committed setString:@""];
                    mark(view, @"voice");
                    key_with(view, 0x35, @"\\x1b", false);
                    mark(view, @"late");
                    insert(view, @"late");
                    require_true(![view hasMarkedText] && committed.length == 0, "Escape handled by kitty let dictation through");

                    // A new keyboard composition can be updated asynchronously and commit on reset.
                    [committed setString:@""];
                    key(view, 0, @"가");
                    mark(view, @"간");
                    commit_on_discard = @"간";
                    [view performSelector:NSSelectorFromString(@"discardIMEComposition")];
                    require_true(marked_on_discard && ![view hasMarkedText] && [committed isEqualToString:@"간"], "reset lost the keyboard IME commit");
                    insert(view, @"🙂");
                    require_true([committed isEqualToString:@"간🙂"], "keyboard reset blocked subsequent input");

                    [committed setString:@""];
                    key(view, 0, @"漢字");
                    key(view, 0x35, @"\\x1b");
                    mark(view, @"かんじ");
                    require_true([preedit(view) isEqualToString:@"かんじ"], "keyboard Escape blocked an asynchronous reading");
                    insert(view, preedit(view));
                    require_true([committed isEqualToString:@"かんじ"], "keyboard Escape blocked the commit");

                    // Even an entirely asynchronous pre-edit can commit during Escape.
                    [committed setString:@""];
                    mark(view, @"간");
                    key(view, 0x35, @"간");
                    insert(view, @"🙂");
                    require_true([committed isEqualToString:@"간🙂"], "commit on Escape was mistaken for cancellation");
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
