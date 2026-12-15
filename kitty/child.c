/*
 * child.c
 * Copyright (C) 2018 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "data-types.h"
#include "safe-wrappers.h"
#include <unistd.h>
#include <sys/stat.h>
#include <fcntl.h>
#include <errno.h>
#include <string.h>
#include <signal.h>
#include <sys/ioctl.h>
#include <termios.h>

// The env vars that are set in the child after fork(), each with a buffer of
// EXTRA_ENV_BUFFER_SIZE bytes after the array of pointers, see spawn()
#define EXTRA_ENV_COUNT 2
#define EXTRA_ENV_BUFFER_SIZE 128

static char **
serialize_string_tuple(PyObject *src, Py_ssize_t extra) {
    const Py_ssize_t sz = PyTuple_GET_SIZE(src);
    size_t required_size = sizeof(char *) * (1 + sz + extra);
    required_size += extra * EXTRA_ENV_BUFFER_SIZE;
    void *block = calloc(required_size, 1);
    if (!block) {
        PyErr_NoMemory();
        return NULL;
    }
    char **ans = block;
    for (Py_ssize_t i = 0; i < sz; i++) {
        PyObject *x = PyTuple_GET_ITEM(src, i);
        if (!PyUnicode_Check(x)) {
            free(block);
            PyErr_SetString(PyExc_TypeError, "string tuple must have only strings");
            return NULL;
        }
        ans[i] = (char *)PyUnicode_AsUTF8(x);
        if (!ans[i]) {
            free(block);
            return NULL;
        }
    }
    return ans;
}

static void
write_to_stderr(const char *text) {
    size_t sz = strlen(text);
    size_t written = 0;
    while (written < sz) {
        ssize_t amt = write(2, text + written, sz - written);
        if (amt == 0) break;
        if (amt < 0) {
            if (errno == EAGAIN || errno == EINTR) continue;
            break;
        }
        written += amt;
    }
}

#define exit_on_err(m)                    \
    {                                     \
        write_to_stderr(m);               \
        write_to_stderr(": ");            \
        write_to_stderr(strerror(errno)); \
        _exit(EXIT_FAILURE);              \
    }

static void
format_env_int(char *buf, size_t bufsz, const char *prefix, int val) {
    // Async-signal-safe replacement for snprintf(buf, bufsz, "%s%d", prefix, val), val must be >= 0
    size_t n = 0;
    while (*prefix && n + 1 < bufsz) buf[n++] = *prefix++;
    char digits[16];
    size_t nd = 0;
    unsigned int v = val < 0 ? 0 : (unsigned int)val;
    do {
        digits[nd++] = '0' + (v % 10);
        v /= 10;
    } while (v && nd < sizeof(digits));
    while (nd && n + 1 < bufsz) buf[n++] = digits[--nd];
    buf[n] = 0;
}

static void
mark_close_on_exec(int fd) {
    // Only async-signal-safe functions are used as this is called in the child after fork()
    int flags = fcntl(fd, F_GETFD);
    if (flags == -1) return; // fd is not open
    if (!(flags & FD_CLOEXEC)) {
        if (fcntl(fd, F_SETFD, flags | FD_CLOEXEC) == -1) exit_on_err("Failed to set the close-on-exec flag on an inherited file descriptor");
    }
}

static void
wait_for_terminal_ready(int fd) {
    char data;
    while (1) {
        int ret = read(fd, &data, 1);
        if (ret == -1 && (errno == EINTR || errno == EAGAIN)) continue;
        break;
    }
}

static PyObject *
spawn(PyObject *self UNUSED, PyObject *args) {
    PyObject *argv_p, *env_p, *handled_signals_p, *pass_fds;
    int master, slave, stdin_read_fd, stdin_write_fd, ready_read_fd, ready_write_fd, forward_stdio;
    const char *kitten_exe, *env_with_pid = NULL;
    char *cwd, *exe;
    if (!PyArg_ParseTuple(
            args,
            "ssO!O!iiiiiiO!spO!|z",
            &exe,
            &cwd,
            &PyTuple_Type,
            &argv_p,
            &PyTuple_Type,
            &env_p,
            &master,
            &slave,
            &stdin_read_fd,
            &stdin_write_fd,
            &ready_read_fd,
            &ready_write_fd,
            &PyTuple_Type,
            &handled_signals_p,
            &kitten_exe,
            &forward_stdio,
            &PyTuple_Type,
            &pass_fds,
            &env_with_pid))
        return NULL;
    // The pid of the child, at most 10 digits, is appended to it in the child
    if (env_with_pid && (!*env_with_pid || strlen(env_with_pid) + 11 > EXTRA_ENV_BUFFER_SIZE)) {
        PyErr_Format(PyExc_ValueError, "The env var to add the pid of the child to is empty or too long: %s", env_with_pid);
        return NULL;
    }
    char name[2048] = {0};
#ifdef __APPLE__
    // ttyname_r() on macOS calls lstat() on every entry in /dev until it finds
    // the pty, so a single stuck entry can hang it. ptsname_r() gets the name
    // from the master with an ioctl() instead.
    // See https://github.com/kovidgoyal/kitty/issues/10741
    int ret = ptsname_r(master, name, sizeof(name) - 1);
#else
    int ret = ttyname_r(slave, name, sizeof(name) - 1);
#endif
    if (ret != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        return NULL;
    }
#ifdef __APPLE__
    // The name came from master, ensure it refers to the same pty as slave
    struct stat slave_st, name_st;
    if (fstat(slave, &slave_st) != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        return NULL;
    }
    if (stat(name, &name_st) != 0) {
        PyErr_SetFromErrnoWithFilename(PyExc_OSError, name);
        return NULL;
    }
    if (slave_st.st_rdev != name_st.st_rdev) {
        PyErr_Format(PyExc_ValueError, "The slave fd %d is not the pty of the master fd %d (%s)", slave, master, name);
        return NULL;
    }
#endif
    char **argv = serialize_string_tuple(argv_p, 0);
    if (!argv) return NULL;
    char **env = serialize_string_tuple(env_p, EXTRA_ENV_COUNT);
    if (!env) {
        free(argv);
        return NULL;
    }
    int handled_signals[16] = {0}, num_handled_signals = MIN((int)arraysz(handled_signals), PyTuple_GET_SIZE(handled_signals_p));
    for (Py_ssize_t i = 0; i < num_handled_signals; i++) handled_signals[i] = PyLong_AsLong(PyTuple_GET_ITEM(handled_signals_p, i));
    if (PyErr_Occurred()) {
        free(argv);
        free(env);
        return NULL;
    }
    // Convert pass_fds to a C array before fork() so that no Python APIs are used in the child
    fd_set passed_fds;
    FD_ZERO(&passed_fds);
    bool has_preserved_fds = false;
    for (Py_ssize_t i = 0; i < PyTuple_GET_SIZE(pass_fds); i++) {
        PyObject *pfd = PyTuple_GET_ITEM(pass_fds, i);
        if (!PyLong_Check(pfd)) {
            free(argv);
            free(env);
            PyErr_SetString(PyExc_TypeError, "pass_fds must contain only integers");
            return NULL;
        }
        long fd = PyLong_AsLong(pfd);
        if (fd == -1 && PyErr_Occurred()) {
            free(argv);
            free(env);
            return NULL;
        }
        if (fd > -1 && fd < FD_SETSIZE) {
            FD_SET((int)fd, &passed_fds);
            has_preserved_fds = true;
        }
    }
    const size_t env_size = PyTuple_GET_SIZE(env_p);
    // The buffers for the extra env vars, after the pointers to all env vars
    // and the terminating NULL, see serialize_string_tuple()
    char *extra_env_buffers = (char *)(env + (env_size + EXTRA_ENV_COUNT + 1));
    size_t num_extra_env = 0;
#define add_extra_env(prefix, val)                                                                 \
    {                                                                                              \
        env[env_size + num_extra_env] = extra_env_buffers + num_extra_env * EXTRA_ENV_BUFFER_SIZE; \
        format_env_int(env[env_size + num_extra_env], EXTRA_ENV_BUFFER_SIZE, prefix, val);         \
        num_extra_env++;                                                                           \
    }

    // PyOS_AfterFork_Child() is deliberately not called in the child. It runs
    // Python code (at fork handlers, thread state re-initialization) and
    // allocates memory, and the Python docs only require it if the child will
    // call back into the interpreter, which ours never does as it execs.
    // Between fork() and exec() the child must use only async-signal-safe
    // functions, macOS kills children that do otherwise with SIGKILL.
    PyOS_BeforeFork();
    pid_t pid = fork();
    switch (pid) {
        case 0: {
            // child
            const struct sigaction act = {.sa_handler = SIG_DFL};

#define SA(which) \
    if (sigaction(which, &act, NULL) != 0) exit_on_err("sigaction() in child process failed");
            for (int si = 0; si < num_handled_signals; si++) { SA(handled_signals[si]); }
            // See _Py_RestoreSignals in signalmodule.c for a list of signals python nukes
#ifdef SIGPIPE
            SA(SIGPIPE)
#endif
#ifdef SIGXFSZ
            SA(SIGXFSZ);
#endif
#ifdef SIGXFZ
            SA(SIGXFZ);
#endif
#undef SA
            sigset_t signals;
            sigemptyset(&signals);
            if (sigprocmask(SIG_SETMASK, &signals, NULL) != 0) exit_on_err("sigprocmask() in child process failed");
            // Use only signal-safe functions (man 7 signal-safety)
            if (chdir(cwd) != 0) {
                if (access(".", X_OK) != 0) { // existing cwd does not exist or dont have permissions for it
                    if (chdir("/") != 0) {}   // ignore failure to chdir to /
                }
            };
            if (setsid() == -1) exit_on_err("setsid() in child process failed");

            // Establish the controlling terminal (see man 7 credentials)
            int tfd = safe_open(name, O_RDWR | O_CLOEXEC, 0);
            if (tfd == -1) exit_on_err("Failed to open controlling terminal");
            // On BSD open() does not establish the controlling terminal
            if (ioctl(tfd, TIOCSCTTY, 0) == -1) exit_on_err("Failed to set controlling terminal with TIOCSCTTY");
            safe_close(tfd, __FILE__, __LINE__);

            if (forward_stdio) {
                int fd = safe_dup(STDOUT_FILENO);
                if (fd < 0) exit_on_err("dup() failed for forwarded STDOUT");
                FD_SET(fd, &passed_fds);
                add_extra_env("KITTY_STDIO_FORWARDED=", fd);
                fd = safe_dup(STDERR_FILENO);
                if (fd < 0) exit_on_err("dup() failed for forwarded STDERR");
                FD_SET(fd, &passed_fds);
                has_preserved_fds = true;
            }

            // getpid() is async-signal-safe, the pid is the one the program
            // exec()ed below has, see launch --hold --wait-for-child-to-exit
            if (env_with_pid) add_extra_env(env_with_pid, getpid());

            // Redirect stdin/stdout/stderr to the pty
            if (safe_dup2(slave, STDOUT_FILENO) == -1) exit_on_err("dup2() failed for fd number 1");
            if (safe_dup2(slave, STDERR_FILENO) == -1) exit_on_err("dup2() failed for fd number 2");
            if (stdin_read_fd > -1) {
                if (safe_dup2(stdin_read_fd, STDIN_FILENO) == -1) exit_on_err("dup2() failed for fd number 0");
                safe_close(stdin_read_fd, __FILE__, __LINE__);
                safe_close(stdin_write_fd, __FILE__, __LINE__);
            } else {
                if (safe_dup2(slave, STDIN_FILENO) == -1) exit_on_err("dup2() failed for fd number 0");
            }
            safe_close(slave, __FILE__, __LINE__);
            safe_close(master, __FILE__, __LINE__);

            // Wait for READY_SIGNAL which indicates kitty has setup the screen object
            safe_close(ready_write_fd, __FILE__, __LINE__);
            wait_for_terminal_ready(ready_read_fd);
            safe_close(ready_read_fd, __FILE__, __LINE__);

            // Ensure any extra fds inherited from parent are closed by exec().
            // They are marked close-on-exec rather than closed, as on macOS
            // some of them may be guarded file descriptors created by system
            // frameworks such as Metal or libdispatch and calling close() on a
            // guarded file descriptor causes the kernel to kill the process
            // with SIGKILL (EXC_GUARD). Guarded file descriptors are always
            // close-on-exec so setting the flag on them is allowed.
            for (int c = 3; c < 256; c++) {
                if (!has_preserved_fds || !FD_ISSET(c, &passed_fds)) mark_close_on_exec(c);
            }

            extern char **environ;
            environ = env;
            execvp(exe, argv);
            // Report the failure and exec kitten instead, so that we are not left
            // with a forked but not exec'ed process
            write_to_stderr("Failed to launch child: ");
            write_to_stderr(exe);
            write_to_stderr("\nWith error: ");
            write_to_stderr(strerror(errno));
            write_to_stderr("\n");
            execlp(kitten_exe, "kitten", "__hold_till_enter__", NULL);
            _exit(EXIT_FAILURE);
            break;
        }
        case -1: {
            int saved_errno = errno;
            PyOS_AfterFork_Parent();
            errno = saved_errno;
            PyErr_SetFromErrno(PyExc_OSError);
            break;
        }
        default: PyOS_AfterFork_Parent(); break;
    }
#undef exit_on_err
#undef add_extra_env
    free(argv);
    free(env);
    if (PyErr_Occurred()) return NULL;
    return PyLong_FromLong(pid);
}

static PyMethodDef module_methods[] = {
    METHODB(spawn, METH_VARARGS), {NULL, NULL, 0, NULL} /* Sentinel */
};


bool
init_child(PyObject *module) {
    PyModule_AddIntMacro(module, CLD_KILLED);
    PyModule_AddIntMacro(module, CLD_STOPPED);
    PyModule_AddIntMacro(module, CLD_EXITED);
    PyModule_AddIntMacro(module, CLD_CONTINUED);
    if (PyModule_AddFunctions(module, module_methods) != 0) return false;
    return true;
}
