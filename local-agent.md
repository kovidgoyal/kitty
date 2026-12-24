initialize_command: make
copy_resource: fonts
copy_build_artifacts: build kitty/launcher shaders glad/out glfw/wayland-* *.so *_generated* *_stub.pyi :!bypy :!fonts :!dependencies :!docs
copy_resource: bypy/b/linux/64/pkg/slang
add_to_path: bypy/b/linux/64/pkg/slang/bin
prepend_to_path: kitty/launcher
pre_commit: ./autoformat
pydep: sphinx-design
post_commit: make

# System Instructions & Project Context

## Project Architecture & Stack
This is a multi-language repository. Adhere strictly to the idiomatic styling, patterns, and type safety of each respective language ecosystem present in the codebase. Do not mix patterns across language boundaries.

When making changes to the Screen struct and related functions in C remember to
make changes to the corresponding Go Screen as well and to add tests in common
JSON test data. Similarly when changing the Go side the C side should be
updated to match.

### Designing and adding escape code protocols

Programs can run in domains, where kitty and the daemon (tools/cmd/domain) can
be of different versions. Output reaches kitty unmodified, but the daemon
restores screens when kitty attaches and answers queries while nothing is
attached. So when designing or adding a protocol, or extending one:

- Design it to degrade when ignored: terminals that do not know it must be able
  to skip it, programs must be able to query for support, and text should not be
  visible only to terminals that know the protocol.
- If it changes what is on the screen or other terminal state, add it to the Go
  Screen, including WriteState(), so that it survives attaching and daemon
  upgrades. Test that.
- Such a protocol must be offered only when both sides support it:
  - Add a name for it to the features of the daemon (protocol.go). kitty must
    behave as if it does not support the protocol in windows of a domain whose
    daemon lacks the feature, including when answering queries.
  - Add a name for it to SUPPORTED_PROTOCOLS in kitty/domains.py. While no
    client is attached, the daemon must report support only if the last client
    listed it (TerminalInfo.Protocols).
  - The state sent to a client, including read-only ones, that does not list it
    (attachment.protocols) must use a fallback, at least keeping the text.
- A protocol that only causes a one-off action needs no state, but its queries
  must still be answered correctly while nothing is attached.
- If it refers to files or shared memory, the daemon must send their contents to
  clients on other computers, see inline_images.go.

## Rules for Code Generation
- **Type Safety**: Enforce strict typing. Never use `any` or loose types.
- **Error Handling**: Implement explicit error handling. Avoid silent failures or empty catch blocks.
- **Dependency Minimization**: Use existing project utilities and native standard libraries before suggesting new external packages.
- **Local Context**: Search the codebase for existing patterns before writing boilerplate structure from scratch.
- **Fast tests**: When writing tests keep them robust, focused and fast, overall runtime of the full test suite is very important.

## Project Execution Workflows
You must always use the following custom scripts to build, verify, and test changes. Do not use generic toolchains such as `go test` or `pytest` or `./setup.py test`.

### 🛠️ Build Commands
Execute the following command to compile all modules and check for syntax or type errors. Do not try to build go code using `go build` or similar generic commands.
```bash
make
```

When creating a work tree always copy the ./fonts directory, otherwise building
in the work tree will fail. If you need to create a debug build, use `make debug`.

### Lint commands

Execute the following two commands to fix any formatting issues in your code:
```
ruff check --fix
```

Run the following command to type check python files:
```
./test.py type-check
```

### 🧪 Test Commands
Execute this command to run the test suite across all language domains:
```bash
./test.py
```

To isolate testing to a specific test use, use the test name without the leading
"test" prefix. For example, to run a python test named test_my_function, use
```bash
./test.py my_function
```

To run all tests in a specific file, for example, in kitty_tests/screen.py, use
```bash
./test.py --module screen
```

To run a Go test named TestMyFunction, use:
```bash
./test.py MyFunction
```

#### Go race detector

When a Go test you write exercises concurrent code (the code under test
starts goroutines, or the test itself does), mark it for the race detector
by putting `//kitty:race` on the line immediately before the func
declaration (after any doc comment):

```go
// TestMyFunction checks ...
//kitty:race
func TestMyFunction(t *testing.T) {
```

Do not mark tests that are purely single threaded, the race detector makes
tests 10-20x slower and finds nothing in them. Marked tests are run under
`go test -race` only when the `--race` flag is passed, which CI does. Locally,
verify your marked tests with:

```bash
./test.py --race MyFunction
```

Failures from the race run are reported as `[race] package.TestName`. Do
not run the full suite with `--race` by default, plain `./test.py` is
the normal way to run tests.

## Remote control API for verification

kitty has a comprehensive remote control API you can use for manual verification of
your changes. Run kitty as:

    kitty -o allow_remote_control=y --listen-on=unix:@test-kitty-xxx

Then, you can take a screenshot of kitty and save it to test.png with:

    kitten @ --to=unix:@test-kitty-xxx screenshot test.png

You can create window and tabs, send key events to kitty, query kitty
state, etc using the various remote control sub-commands, which you can query
using:

    kitten @ --help


## Verification Pipeline

Before declaring a task complete, you must follow this exact verification lifecycle:
1. Run the linting tools above to cleanup any simple issues in your code
2. Run the local **Build Command** to guarantee zero compilation or compilation-stage type errors.
3. Run the local **Test Command** to run the full test suite
4. If errors occur, analyze the stdout logs completely before writing a fix. Do not guess.
5. If your changes involve rendering changes to kitty manually verify
   them by running kitty and using the remote control API as described above.
6. If the change you have made is user facing, and you are on master, update the docs/changelog.rst
   file with a brief description of your changes
7. If you changed docs or added new options/cli flags or similar run:
    make FAIL_WARN=1 docs
    to make sure docs are not broken
