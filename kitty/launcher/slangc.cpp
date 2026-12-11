/*
 * slangc.cpp
 * Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

// kitty-slangc: a wrapper around the shader-slang compiler library. Run with
// slangc command line arguments it compiles once, exactly like slangc. Run with
// the single argument --server it compiles many times, reusing one slang global
// session, whose creation is the bulk of the cost of running slangc. Run with
// the single argument --version it prints the slang version without creating a
// global session. See kitty/shaders/slangc.py for the client and a description
// of the protocol.

#include <slang.h>

#include <cerrno>
#include <csignal>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <exception>
#include <fcntl.h>
#include <iostream>
#include <string>
#include <string_view>
#include <unistd.h>
#include <vector>

namespace {

enum class Op : uint32_t { compile = 1, crash = 2 };
// The server exits after sending the response
constexpr uint32_t response_flag_exiting = 1;

// The exit status of slangc for a slang result, see TestToolUtil::getReturnCode() in slang
int
exit_status(SlangResult res) {
    switch (res) {
        case SLANG_OK: return 0;
        case SLANG_E_INTERNAL_FAIL: return 255;
        case SLANG_FAIL: return 1;
        case SLANG_E_NOT_AVAILABLE: return 2;
        default: return SLANG_SUCCEEDED(res) ? 0 : 1;
    }
}

// Collects the output slang writes to one of its writer channels
class BufferWriter final : public ISlangWriter {
  public:
    std::string data;

    SLANG_NO_THROW SlangResult SLANG_MCALL
    queryInterface(SlangUUID const &uuid, void **out) override {
        const SlangUUID unknown_id = ISlangUnknown::getTypeGuid(), writer_id = ISlangWriter::getTypeGuid();
        if (memcmp(&uuid, &unknown_id, sizeof(uuid)) == 0 || memcmp(&uuid, &writer_id, sizeof(uuid)) == 0) {
            *out = static_cast<ISlangWriter *>(this);
            return SLANG_OK;
        }
        *out = nullptr;
        return SLANG_E_NO_INTERFACE;
    }
    // Instances live on the stack and outlive the compile requests using them
    SLANG_NO_THROW uint32_t SLANG_MCALL
    addRef() override {
        return 1;
    }
    SLANG_NO_THROW uint32_t SLANG_MCALL
    release() override {
        return 1;
    }
    SLANG_NO_THROW char *SLANG_MCALL
    beginAppendBuffer(size_t max_num_chars) override {
        append_buffer.resize(max_num_chars);
        return append_buffer.data();
    }
    SLANG_NO_THROW SlangResult SLANG_MCALL
    endAppendBuffer(char *buffer, size_t num_chars) override {
        data.append(buffer, num_chars);
        return SLANG_OK;
    }
    SLANG_NO_THROW SlangResult SLANG_MCALL
    write(const char *chars, size_t num_chars) override {
        data.append(chars, num_chars);
        return SLANG_OK;
    }
    SLANG_NO_THROW void SLANG_MCALL
    flush() override {}
    SLANG_NO_THROW SlangBool SLANG_MCALL
    isConsole() override {
        return false;
    }
    SLANG_NO_THROW SlangResult SLANG_MCALL
    setMode(SlangWriterMode) override {
        return SLANG_OK;
    }

  private:
    std::vector<char> append_buffer;
};

struct Result {
    int status = 0;
    std::string out, err;
    // An exception escaped from slang, after which the state of the global
    // session cannot be trusted
    bool poisoned = false;
};

slang::IGlobalSession *
create_global_session(std::string &err) {
    // The same settings as slangc uses
    SlangGlobalSessionDesc desc = {};
    desc.enableGLSL = true;
    slang::IGlobalSession *session = nullptr;
    SlangResult res = slang_createGlobalSession2(&desc, &session);
    if (SLANG_FAILED(res) || !session) {
        err = "Failed to create the slang global session with error code: " + std::to_string(res) + "\n";
        return nullptr;
    }
    return session;
}

// Compile exactly as slangc does, see source/slangc/main.cpp in slang
Result
compile(slang::IGlobalSession *session, const std::vector<const char *> &args) {
    Result ans;
    BufferWriter out, err;
    slang::ICompileRequest *request = nullptr;
#pragma GCC diagnostic push
#pragma GCC diagnostic ignored "-Wdeprecated-declarations"
    SlangResult res = session->createCompileRequest(&request);
#pragma GCC diagnostic pop
    if (SLANG_FAILED(res) || !request) {
        ans.status = 1;
        ans.err = "Failed to create a slang compile request with error code: " + std::to_string(res) + "\n";
        return ans;
    }
    try {
        request->setWriter(SLANG_WRITER_CHANNEL_DIAGNOSTIC, &err);
        request->setWriter(SLANG_WRITER_CHANNEL_STD_ERROR, &err);
        request->setWriter(SLANG_WRITER_CHANNEL_STD_OUTPUT, &out);
        request->setCommandLineCompilerMode();
        res = request->processCommandLineArguments(args.data(), static_cast<int>(args.size()));
        if (SLANG_SUCCEEDED(res)) {
            res = request->compile();
            res = SLANG_FAILED(res) ? SLANG_E_INTERNAL_FAIL : res;
        }
    } catch (const std::exception &e) {
        err.data += std::string("internal compiler error: ") + e.what() + "\n";
        res = SLANG_FAIL;
        ans.poisoned = true;
    } catch (...) {
        err.data += "internal compiler error: an unknown exception was raised by slang\n";
        res = SLANG_FAIL;
        ans.poisoned = true;
    }
    request->release();
    ans.status = exit_status(res);
    ans.out = std::move(out.data);
    ans.err = std::move(err.data);
    return ans;
}

bool
write_all(int fd, const char *data, size_t sz) {
    while (sz) {
        ssize_t n = ::write(fd, data, sz);
        if (n < 0) {
            if (errno == EINTR) continue;
            return false;
        }
        data += n;
        sz -= static_cast<size_t>(n);
    }
    return true;
}

int
compile_once(int argc, char **argv) {
    std::string err;
    slang::IGlobalSession *session = create_global_session(err);
    if (!session) {
        std::cerr << err;
        return 1;
    }
    std::vector<const char *> args(argv + 1, argv + argc);
    Result r = compile(session, args);
    if (!write_all(STDOUT_FILENO, r.out.data(), r.out.size()) || !write_all(STDERR_FILENO, r.err.data(), r.err.size())) return 1;
    return r.status;
}

// The server {{{
// All integers in the protocol are little endian
class Server {
  public:
    int run();

  private:
    int input_fd = -1, output_fd = -1, devnull_fd = -1, stdin_fd = -1, cwd_fd = -1;
    std::string read_buf, write_buf;
    size_t read_pos = 0;
    slang::IGlobalSession *session = nullptr;

    bool setup(std::string &err);
    bool fill(size_t sz);
    bool read_u32(uint32_t &val);
    bool read_bytes(std::string &val);
    void put_u32(uint32_t val);
    void put_bytes(std::string_view val);
    bool send_response(int status, std::string_view out, std::string_view err, bool exiting = false);
    bool handle_compile();
    Result prepare_and_compile(const std::string &cwd, const std::string &input, const std::vector<std::string> &args);
};

bool
Server::fill(size_t sz) {
    if (read_pos) {
        read_buf.erase(0, read_pos);
        read_pos = 0;
    }
    char buf[64 * 1024];
    while (read_buf.size() < sz) {
        ssize_t n = ::read(input_fd, buf, sizeof(buf));
        if (n < 0) {
            if (errno == EINTR) continue;
            perror("kitty-slangc: failed to read request");
            return false;
        }
        if (n == 0) return false;
        read_buf.append(buf, static_cast<size_t>(n));
    }
    return true;
}

bool
Server::read_u32(uint32_t &val) {
    if (read_buf.size() - read_pos < 4 && !fill(4)) return false;
    const auto *p = reinterpret_cast<const unsigned char *>(read_buf.data() + read_pos);
    val = uint32_t(p[0]) | (uint32_t(p[1]) << 8) | (uint32_t(p[2]) << 16) | (uint32_t(p[3]) << 24);
    read_pos += 4;
    return true;
}

bool
Server::read_bytes(std::string &val) {
    uint32_t sz;
    if (!read_u32(sz)) return false;
    if (read_buf.size() - read_pos < sz && !fill(sz)) return false;
    val.assign(read_buf, read_pos, sz);
    read_pos += sz;
    return true;
}

void
Server::put_u32(uint32_t val) {
    char b[4] = {char(val & 0xff), char((val >> 8) & 0xff), char((val >> 16) & 0xff), char((val >> 24) & 0xff)};
    write_buf.append(b, sizeof(b));
}

void
Server::put_bytes(std::string_view val) {
    put_u32(static_cast<uint32_t>(val.size()));
    write_buf.append(val);
}

bool
Server::send_response(int status, std::string_view out, std::string_view err, bool exiting) {
    write_buf.clear();
    put_u32(static_cast<uint32_t>(status));
    put_u32(exiting ? response_flag_exiting : 0);
    put_bytes(out);
    put_bytes(err);
    if (!write_all(output_fd, write_buf.data(), write_buf.size())) {
        perror("kitty-slangc: failed to write response");
        return false;
    }
    return true;
}

bool
Server::setup(std::string &err) {
    auto fail = [&err](const char *what) {
        err = std::string(what) + ": " + strerror(errno) + "\n";
        return false;
    };
    // A client that goes away is detected via write errors
    signal(SIGPIPE, SIG_IGN);
    // Move the protocol off stdin and stdout so that nothing slang does with
    // those can interfere with it. stdin is replaced per request by a file
    // containing the request's input and stdout is sent to stderr.
    if ((input_fd = fcntl(STDIN_FILENO, F_DUPFD_CLOEXEC, 3)) < 0) return fail("Failed to dup stdin");
    if ((output_fd = fcntl(STDOUT_FILENO, F_DUPFD_CLOEXEC, 3)) < 0) return fail("Failed to dup stdout");
    if ((devnull_fd = open("/dev/null", O_RDONLY | O_CLOEXEC)) < 0) return fail("Failed to open /dev/null");
    if (dup2(devnull_fd, STDIN_FILENO) < 0) return fail("Failed to replace stdin");
    if (dup2(STDERR_FILENO, STDOUT_FILENO) < 0) return fail("Failed to replace stdout");
    FILE *f = tmpfile();
    if (!f) return fail("Failed to create a temporary file");
    stdin_fd = fileno(f);
    if ((cwd_fd = open(".", O_RDONLY | O_DIRECTORY | O_CLOEXEC)) < 0) return fail("Failed to open the working directory");
    return (session = create_global_session(err)) != nullptr;
}

Result
Server::prepare_and_compile(const std::string &cwd, const std::string &input, const std::vector<std::string> &args) {
    Result ans;
    auto fail = [&ans](const std::string &what) {
        ans.status = 1;
        ans.err = "kitty-slangc: " + what + ": " + strerror(errno) + "\n";
        return ans;
    };
    if (ftruncate(stdin_fd, 0) != 0 || lseek(stdin_fd, 0, SEEK_SET) != 0) return fail("Failed to truncate the stdin file");
    if (!write_all(stdin_fd, input.data(), input.size())) return fail("Failed to write the stdin file");
    if (lseek(stdin_fd, 0, SEEK_SET) != 0 || dup2(stdin_fd, STDIN_FILENO) < 0) return fail("Failed to replace stdin");
    // Forget any EOF or buffered data from reading the previous request's input
    clearerr(stdin);
    std::cin.clear();
    if (!cwd.empty() && chdir(cwd.c_str()) != 0) return fail("Failed to change to the working directory: " + cwd);
    std::vector<const char *> argv;
    argv.reserve(args.size());
    for (const auto &a : args) argv.push_back(a.c_str());
    ans = compile(session, argv);
    if (!cwd.empty() && fchdir(cwd_fd) != 0) {
        // Paths in later requests would be resolved incorrectly
        ans.err += std::string("kitty-slangc: Failed to restore the working directory: ") + strerror(errno) + "\n";
        ans.poisoned = true;
    }
    if (dup2(devnull_fd, STDIN_FILENO) < 0) {
        ans.err += std::string("kitty-slangc: Failed to restore stdin: ") + strerror(errno) + "\n";
        ans.poisoned = true;
    }
    return ans;
}

bool
Server::handle_compile() {
    std::string cwd, input;
    uint32_t argc;
    if (!read_bytes(cwd) || !read_bytes(input) || !read_u32(argc)) return false;
    std::vector<std::string> args(argc);
    for (auto &a : args) {
        if (!read_bytes(a)) return false;
    }
    Result r = prepare_and_compile(cwd, input, args);
    return send_response(r.status, r.out, r.err, r.poisoned) && !r.poisoned;
}

int
Server::run() {
    std::string err;
    if (!setup(err)) {
        // Report the failure to the client as well, as stderr might be going nowhere
        std::cerr << "kitty-slangc: " << err;
        if (output_fd > -1) send_response(1, "", err, true);
        return 1;
    }
    // The handshake, which tells the client the server is ready, and the slang version
    if (!send_response(0, session->getBuildTagString(), "")) return 1;
    while (true) {
        uint32_t op;
        if (!read_u32(op)) return 0; // client closed the connection
        switch (static_cast<Op>(op)) {
            case Op::compile:
                if (!handle_compile()) return 1;
                break;
            case Op::crash:
                // Used to test the handling of crashes in the compiler by the
                // client. Not abort() so that no core dump or crash report is created.
                raise(SIGKILL);
                return 1;
            default: std::cerr << "kitty-slangc: unknown request type: " << op << std::endl; return 1;
        }
    }
}
// }}}

} // namespace

int
main(int argc, char **argv) {
    if (argc == 2 && strcmp(argv[1], "--server") == 0) {
        Server server;
        return server.run();
    }
    if (argc == 2 && strcmp(argv[1], "--version") == 0) {
        const char *v = spGetBuildTagString();
        std::cout << (v ? v : "") << '\n';
        return 0;
    }
    return compile_once(argc, argv);
}
