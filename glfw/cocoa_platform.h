//========================================================================
// GLFW 3.4 macOS - www.glfw.org
//------------------------------------------------------------------------
// Copyright (c) 2009-2019 Camilla Löwy <elmindreda@glfw.org>
//
// This software is provided 'as-is', without any express or implied
// warranty. In no event will the authors be held liable for any damages
// arising from the use of this software.
//
// Permission is granted to anyone to use this software for any purpose,
// including commercial applications, and to alter it and redistribute it
// freely, subject to the following restrictions:
//
// 1. The origin of this software must not be misrepresented; you must not
//    claim that you wrote the original software. If you use this software
//    in a product, an acknowledgment in the product documentation would
//    be appreciated but is not required.
//
// 2. Altered source versions must be plainly marked as such, and must not
//    be misrepresented as being the original software.
//
// 3. This notice may not be removed or altered from any source
//    distribution.
//
//========================================================================

#include <stdint.h>
#include <dlfcn.h>

#include <Carbon/Carbon.h>
#if defined(__OBJC__)
#import <Cocoa/Cocoa.h>
#else
typedef void *id;
#endif

// NOTE: Many Cocoa enum values have been renamed and we need to build across
//       SDK versions where one is unavailable or the other deprecated
//       We use the newer names in code and these macros to handle compatibility
#if MAC_OS_X_VERSION_MAX_ALLOWED < 101200
#define NSBitmapFormatAlphaNonpremultiplied NSAlphaNonpremultipliedBitmapFormat
#define NSEventMaskAny NSAnyEventMask
#define NSEventMaskKeyUp NSKeyUpMask
#define NSEventModifierFlagCapsLock NSAlphaShiftKeyMask
#define NSEventModifierFlagCommand NSCommandKeyMask
#define NSEventModifierFlagControl NSControlKeyMask
#define NSEventModifierFlagDeviceIndependentFlagsMask NSDeviceIndependentModifierFlagsMask
#define NSEventModifierFlagOption NSAlternateKeyMask
#define NSEventModifierFlagShift NSShiftKeyMask
#define NSEventTypeApplicationDefined NSApplicationDefined
#define NSWindowStyleMaskBorderless NSBorderlessWindowMask
#define NSWindowStyleMaskClosable NSClosableWindowMask
#define NSWindowStyleMaskMiniaturizable NSMiniaturizableWindowMask
#define NSWindowStyleMaskResizable NSResizableWindowMask
#define NSWindowStyleMaskTitled NSTitledWindowMask
#endif

#if (MAC_OS_X_VERSION_MAX_ALLOWED < 101400)
#define NSPasteboardTypeFileURL NSFilenamesPboardType
#define NSBitmapFormatAlphaNonpremultiplied NSAlphaNonpremultipliedBitmapFormat
#define NSPasteboardTypeString NSStringPboardType
#define NSOpenGLContextParameterSurfaceOpacity NSOpenGLCPSurfaceOpacity
#endif

typedef int (*GLFWcocoatextinputfilterfun)(int, int, unsigned int, unsigned long);
typedef bool (*GLFWapplicationshouldhandlereopenfun)(int);
typedef bool (*GLFWhandleurlopen)(const char *);
typedef void (*GLFWapplicationwillfinishlaunchingfun)(bool);
typedef bool (*GLFWcocoatogglefullscreenfun)(GLFWwindow *);
typedef void (*GLFWcocoarenderframefun)(GLFWwindow *);
typedef void (*GLFWcocoafullscreenchangedfun)(GLFWwindow *, bool);

typedef VkFlags VkMacOSSurfaceCreateFlagsMVK;
typedef VkFlags VkMetalSurfaceCreateFlagsEXT;

typedef struct VkMacOSSurfaceCreateInfoMVK {
    VkStructureType sType;
    const void *pNext;
    VkMacOSSurfaceCreateFlagsMVK flags;
    const void *pView;
} VkMacOSSurfaceCreateInfoMVK;

typedef struct VkMetalSurfaceCreateInfoEXT {
    VkStructureType sType;
    const void *pNext;
    VkMetalSurfaceCreateFlagsEXT flags;
    const void *pLayer;
} VkMetalSurfaceCreateInfoEXT;

typedef VkResult(APIENTRY *PFN_vkCreateMacOSSurfaceMVK)(VkInstance, const VkMacOSSurfaceCreateInfoMVK *, const VkAllocationCallbacks *, VkSurfaceKHR *);
typedef VkResult(APIENTRY *PFN_vkCreateMetalSurfaceEXT)(VkInstance, const VkMetalSurfaceCreateInfoEXT *, const VkAllocationCallbacks *, VkSurfaceKHR *);

#include "posix_thread.h"
#include "cocoa_joystick.h"

#define _glfw_dlopen(name) dlopen(name, RTLD_LAZY | RTLD_LOCAL)
#define _glfw_dlclose(handle) dlclose(handle)
#define _glfw_dlsym(handle, name) dlsym(handle, name)

#define _GLFW_PLATFORM_WINDOW_STATE _GLFWwindowNS ns
#define _GLFW_PLATFORM_LIBRARY_WINDOW_STATE _GLFWlibraryNS ns
#define _GLFW_PLATFORM_LIBRARY_TIMER_STATE _GLFWtimerNS ns
#define _GLFW_PLATFORM_MONITOR_STATE _GLFWmonitorNS ns
#define _GLFW_PLATFORM_CURSOR_STATE _GLFWcursorNS ns

// HIToolbox.framework pointer typedefs
#define kTISPropertyUnicodeKeyLayoutData _glfw.ns.tis.kPropertyUnicodeKeyLayoutData
typedef TISInputSourceRef (*PFN_TISCopyCurrentKeyboardLayoutInputSource)(void);
#define TISCopyCurrentKeyboardLayoutInputSource _glfw.ns.tis.CopyCurrentKeyboardLayoutInputSource
typedef void *(*PFN_TISGetInputSourceProperty)(TISInputSourceRef, CFStringRef);
#define TISGetInputSourceProperty _glfw.ns.tis.GetInputSourceProperty
typedef UInt8 (*PFN_LMGetKbdType)(void);
#define LMGetKbdType _glfw.ns.tis.GetKbdType

typedef struct _GLFWDropData {
    const char **mimes; // Original MIME list; strings are owned here, never reordered
    size_t mimes_count;
    const char **copy_mimes; // Working copy passed to callbacks; pointers into mimes[]
    size_t copy_mimes_count; // Accepted count after last callback
    bool drag_accepted;
    struct {
        unsigned long long request_id;
        id temp_dir;
        id data_map; // map MIME to NSError or NSInputStream
        id path_map; // map MIME to NSError or NSInputStream or NSUrl
        id pending_requests;
        bool promises_loaded;
        bool keep_temp_dir; // when true temp_dir is not deleted at end of drop, the application owns it
    } in_progress_drop;
} _GLFWDropData;

// Cocoa-specific per-window data
//
typedef struct _GLFWwindowNS {
    id object;
    id delegate;
    id view;
    id layer;
    long attention_request_id;
    bool attention_requested;

    bool maximized;
    bool retina;
    bool in_traditional_fullscreen;
    bool in_fullscreen_transition;
    unsigned fullscreen_after_show_retries;
    // A window created fullscreen that has not yet become fullscreen
    bool fullscreen_after_show_pending;
    bool suppress_frame_constraints;
    id notch_cover_window;
    unsigned int notch_cover_color;
    float notch_cover_opacity;
    bool titlebar_hidden;
    unsigned long pre_full_screen_style_mask;
    CGRect pre_traditional_fullscreen_frame;

    // Cached window properties to filter out duplicate events
    int width, height;
    int fbWidth, fbHeight;
    float xscale, yscale;
    int blur_radius;
    bool live_resize_in_progress;
    struct {
        struct {
            CGFloat red, green, blue, alpha;
            bool was_set;
        } color;
        bool transparent;
    } last_applied_titlebar_settings;

    // The total sum of the distances the cursor has been warped
    // since the last cursor motion event was processed
    // This is kept to counteract Cocoa doing the same internally
    double cursorWarpDeltaX, cursorWarpDeltaY;

    // The text input filter callback
    GLFWcocoatextinputfilterfun textInputFilterCallback;
    // The toggle fullscreen intercept callback
    GLFWcocoatogglefullscreenfun toggleFullscreenCallback;
    // Called when a Cocoa fullscreen transition ends, successfully or not
    GLFWcocoafullscreenchangedfun fullscreenChangedCallback;
    // Dead key state
    UInt32 deadKeyState;

    // Layer shell windows
    struct {
        bool is_active;
        GLFWLayerShellConfig config;
    } layer_shell;

    // Whether a render frame has been requested for this window
    bool renderFrameRequested;
    GLFWcocoarenderframefun renderFrameCallback;
    monotonic_t framePeriod;
    // When drawing of the current contents started, as reported when requesting a render frame
    monotonic_t lastDrawnAt;
    // update cursor after switching desktops with Mission Control
    bool delayed_cursor_update_requested;
    GLFWcocoarenderframefun resizeCallback;

    // Cached MIME types from drag enter (for move events)
    _GLFWDropData drop_data;
    unsigned long long drop_request_counter;

} _GLFWwindowNS;

// Cocoa-specific global data
//
typedef struct _GLFWlibraryNS {
    CGEventSourceRef eventSource;
    id delegate;
    bool finishedLaunching;
    bool cursorHidden;
    bool search_menus_for_all_keys;
    TISInputSourceRef inputSource;
    IOHIDManagerRef hidManager;
    id unicodeData;
    id helper;
    id keyUpMonitor, keyDownMonitor, flagsChangedMonitor;
    id appleSettings;
    id nibObjects;

    char keyName[64];
    char text[512];
    CGPoint cascadePoint;
    // Where to place the cursor when re-enabled
    double restoreCursorPosX, restoreCursorPosY;
    // The window whose disabled cursor mode is active
    _GLFWwindow *disabledCursorWindow;
    pid_t previous_front_most_application;

    struct {
        CFBundleRef bundle;
        PFN_TISCopyCurrentKeyboardLayoutInputSource CopyCurrentKeyboardLayoutInputSource;
        PFN_TISGetInputSourceProperty GetInputSourceProperty;
        PFN_LMGetKbdType GetKbdType;
        CFStringRef kPropertyUnicodeKeyLayoutData;
    } tis;

    // the callback to handle url open events
    GLFWhandleurlopen url_open_callback;

    // Active drag session (NSDraggingSession*) and view (NSView*)
    id drag_session, drag_view, drag_image;
} _GLFWlibraryNS;

// Cocoa-specific per-monitor data
//
typedef struct _GLFWmonitorNS {
    CGDirectDisplayID displayID;
    CGDisplayModeRef previousMode;
    uint32_t unitNumber;
    id screen;
    double fallbackRefreshRate;

} _GLFWmonitorNS;

// Cocoa-specific per-cursor data
//
typedef struct _GLFWcursorNS {
    id object;

} _GLFWcursorNS;

// Cocoa-specific global timer data
//
typedef struct _GLFWtimerNS {
    uint64_t frequency;

} _GLFWtimerNS;

void _glfwPollMonitorsNS(void);
void _glfwSetVideoModeNS(_GLFWmonitor *monitor, const GLFWvidmode *desired);
void _glfwRestoreVideoModeNS(_GLFWmonitor *monitor);

float _glfwTransformYNS(float y);

void *_glfwLoadLocalVulkanLoaderNS(void);


// display links
void _glfwClearDisplayLinks(void);
void _glfwRestartDisplayLinks(void);
unsigned _glfwCreateDisplayLink(CGDirectDisplayID);
void _glfwRequestRenderFrame(_GLFWwindow *w, bool without_delay);

// event loop
void _glfwCocoaPostEmptyEvent(void);

uint32_t vk_to_unicode_key_with_current_layout(uint16_t keycode);

#if defined(__OBJC__)
// Objective-C exceptions must not unwind through the C code that calls into
// GLFW, as that leaves it in an inconsistent state, for example, when the VT
// parser is in the middle of dispatching an escape code. Entry points called
// from C code catch and log them using these macros. With the zero cost
// exception model used on 64-bit macOS, there is no overhead unless an
// exception is actually thrown. Use as:
//     GLFW_GUARD_BEGIN; ... function body ... GLFW_GUARD_END(return value on exception);
void _glfwCocoaLogException(id exception, const char *where);
#define GLFW_GUARD_BEGIN @try {
#define GLFW_GUARD_END(...)                                         \
    }                                                               \
    @catch (id glfw_guard_exception) {                              \
        static unsigned glfw_guard_reports = 0;                     \
        if (glfw_guard_reports < 8) {                               \
            glfw_guard_reports++;                                   \
            _glfwCocoaLogException(glfw_guard_exception, __func__); \
        }                                                           \
        return __VA_ARGS__;                                         \
    }
#endif
