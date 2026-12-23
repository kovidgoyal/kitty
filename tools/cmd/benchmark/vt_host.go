// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime/pprof"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/vt"

	"golang.org/x/sys/unix"
)

type HostOptions struct {
	Engine      string
	Repetitions int
	Scrollback  int
	Columns     int
	Lines       int
	ReadSize    int
	CpuProfile  string
	InMemory    bool
}

var host_opts HostOptions

const (
	// The same cell size as benchmark.py
	host_cell_width, host_cell_height = 10, 20
	// Both pixel dimensions must fit in the winsize of the pty.
	max_host_columns, max_host_lines = math.MaxUint16 / host_cell_width, math.MaxUint16 / host_cell_height
)

func (opts *HostOptions) resolve_screen_size(terminal_size unix.Winsize) {
	opts.Columns = cmp.Or(opts.Columns, min(max_host_columns, int(terminal_size.Col)), 80)
	opts.Lines = cmp.Or(opts.Lines, min(max_host_lines, int(terminal_size.Row)), 25)
}

// Writes the replies of the terminal to the master of the pty. The handlers ignore errors writing replies, so the
// first one is recorded here, to report after the benchmark.
type reply_writer struct {
	fd  int
	err error
}

func (self *reply_writer) Write(p []byte) (written int, err error) {
	for written < len(p) {
		n, werr := unix.Write(self.fd, p[written:])
		if werr != nil {
			if werr == unix.EINTR || werr == unix.EAGAIN {
				continue
			}
			err = fmt.Errorf("Failed to write a reply to the pty: %w", werr)
			if self.err == nil {
				self.err = err
			}
			return
		}
		written += n
	}
	return
}

// A parser handler that does nothing but answer the device status query the benchmark ends with
type noop_host struct {
	vt.NoopHandler
	output *reply_writer
}

func (self *noop_host) ReportDeviceStatus(which uint, private bool) {
	if which == 5 && !private {
		_, _ = self.output.Write([]byte("\x1b[0n")) // the error is recorded in output
	}
}

// Appends data to the first tail_len bytes of tail, dropping the oldest bytes so that it fits, and returns the new
// length, so that tail holds the last bytes of everything appended, in order
func append_to_tail(tail []byte, tail_len int, data []byte) int {
	if len(data) >= len(tail) {
		return copy(tail, data[len(data)-len(tail):])
	}
	if keep := len(tail) - len(data); tail_len > keep {
		copy(tail, tail[tail_len-keep:tail_len])
		tail_len = keep
	}
	return tail_len + copy(tail[tail_len:], data)
}

func new_engine(name string, output *reply_writer) (vt.Handler, error) {
	switch name {
	case "noop":
		return &noop_host{output: output}, nil
	case "screen":
		s, err := vt.NewScreen(uint(host_opts.Columns), uint(host_opts.Lines), uint(host_opts.Scrollback))
		if err != nil {
			return nil, err
		}
		s.CellWidth, s.CellHeight = host_cell_width, host_cell_height
		s.Output = output
		return s, nil
	}
	return nil, fmt.Errorf("Unknown engine: %s", name)
}

// Returns zero when there is no more data
func read_from_pty(fd int, buf []byte) (int, error) {
	for {
		n, err := unix.Read(fd, buf)
		switch err {
		case nil:
			return n, nil
		case unix.EINTR, unix.EAGAIN:
			continue
		case unix.EIO: // the child exited, closing the last file descriptor of the slave
			return 0, nil
		default:
			return 0, fmt.Errorf("Failed to read from the pty: %w", err)
		}
	}
}

// Run the benchmarks as a terminal, with a Go parser and the handler of the engine on the master of a pty, the
// way benchmark.py runs them with the C parser and Screen
func run_host(benchmarks []string) (err error) {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	master, slave, err := tty.OpenPty()
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(master) }()
	// Closed explicitly once the child has started, closing it again here only matters for the errors before that
	defer func() { _ = slave.Close() }()
	ws := &unix.Winsize{Row: uint16(host_opts.Lines), Col: uint16(host_opts.Columns), Xpixel: uint16(host_opts.Columns * host_cell_width), Ypixel: uint16(host_opts.Lines * host_cell_height)}
	if err = unix.IoctlSetWinsize(master, unix.TIOCSWINSZ, ws); err != nil {
		return err
	}
	replies := &reply_writer{fd: master}
	handler, err := new_engine(host_opts.Engine, replies)
	if err != nil {
		return err
	}
	parser := vt.NewParser(handler)
	output, err := os.CreateTemp("", "kitty-benchmark-*.json")
	if err != nil {
		return err
	}
	if err = output.Close(); err != nil {
		return err
	}
	defer func() { _ = os.Remove(output.Name()) }()
	if host_opts.CpuProfile != "" {
		f, err := os.Create(host_opts.CpuProfile)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if err = pprof.StartCPUProfile(f); err != nil {
			return err
		}
		defer pprof.StopCPUProfile()
	}
	args := []string{"__benchmark__", "--repetitions", fmt.Sprint(host_opts.Repetitions), "--output", output.Name()}
	cmd := exec.Command(exe, append(args, benchmarks...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err = cmd.Start(); err != nil {
		return err
	}
	child_running := true
	defer func() {
		if child_running {
			if kerr := cmd.Process.Kill(); kerr != nil {
				err = errors.Join(err, fmt.Errorf("Failed to kill the benchmark: %w", kerr))
			}
			_ = cmd.Wait() // always fails as the child was killed, this is only to reap it
		}
	}()
	// so that reading from the master fails once the child exits
	if err = slave.Close(); err != nil {
		return err
	}
	// Read in a goroutine, as C does in its I/O thread, so that reading and parsing happen at the same time
	ring := new_input_ring(host_opts.ReadSize)
	var tail [4096]byte
	tail_len := 0
	start := time.Now()
	go ring.fill(func(buf []byte) (int, error) { return read_from_pty(master, buf) })
	if err = ring.drain(func(data []byte) {
		parser.Parse(data)
		// For the error message if the benchmark fails
		tail_len = append_to_tail(tail[:], tail_len, data)
	}); err != nil {
		return err
	}
	elapsed := time.Since(start)
	child_running = false
	if err = cmd.Wait(); err != nil {
		return errors.Join(fmt.Errorf("The benchmark failed: %w, its output ended with: %q", err, string(tail[:tail_len])), replies.err)
	}
	if replies.err != nil {
		return replies.err
	}
	data, err := os.ReadFile(output.Name())
	if err != nil {
		return err
	}
	var results []json_result
	if err = json.Unmarshal(data, &results); err != nil {
		return err
	}
	fmt.Printf("Engine: Go parser with %s, %dx%d, scrollback %d, buffer of %d bytes (total %v)\n", host_opts.Engine, host_opts.Columns, host_opts.Lines, host_opts.Scrollback, host_opts.ReadSize, elapsed.Round(time.Millisecond))
	mlen := 10
	for _, r := range results {
		mlen = max(mlen, len(r.Description))
	}
	for _, r := range results {
		cells := ""
		if r.CellsPerSecond > 0 {
			cells = fmt.Sprintf(" @ \x1b[32m%.1f\x1b[m Mcells/s", r.CellsPerSecond/1e6)
		}
		d := round(time.Duration(r.Duration*float64(time.Second)), 2)
		fmt.Printf("  %-*s : %-10v @ \x1b[32m%-7.1f\x1b[m MB/s%s\n", mlen, r.Description, d, r.MBPerSecond, cells)
	}
	return nil
}

// Run the benchmarks without a pty, giving the data to the parser from memory, so that only the time taken by the parser
// and the handler is measured, not that of reading from the pty. benchmark.py --in-memory does the same for C.
func run_in_memory(benchmarks []string) (err error) {
	if host_opts.CpuProfile != "" {
		f, err := os.Create(host_opts.CpuProfile)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if err = pprof.StartCPUProfile(f); err != nil {
			return err
		}
		defer pprof.StopCPUProfile()
	}
	read_buf := make([]byte, host_opts.ReadSize)
	defer func() { payload_consumer = nil }()
	payload_consumer = func(p payload, _ run_settings) (duration time.Duration, reps int, err error) {
		handler, err := new_engine(host_opts.Engine, &reply_writer{fd: -1})
		if err != nil {
			return 0, 0, err
		}
		parser := vt.NewParser(handler)
		parser.Parse([]byte(p.setup))
		data := []byte(p.data + p.end_of_loop)
		// the first repetition is only to warm up
		for reps = -1; reps < host_opts.Repetitions; reps++ {
			for pos := 0; pos < len(data); {
				// as when reading from a pty, the copy is not part of the measurement
				n := copy(read_buf, data[pos:])
				pos += n
				start := time.Now()
				parser.Parse(read_buf[:n])
				if reps > -1 {
					duration += time.Since(start)
				}
			}
		}
		return
	}
	var results []result
	for _, b := range all_benchmarks() {
		if slices.Contains(benchmarks, b.name) {
			r, err := b.run()
			if err != nil {
				return err
			}
			results = append(results, r)
		}
	}
	fmt.Printf("Engine: Go parser with %s, %dx%d, scrollback %d, from memory in chunks of %d bytes\n", host_opts.Engine, host_opts.Columns, host_opts.Lines, host_opts.Scrollback, host_opts.ReadSize)
	mlen := 10
	for _, r := range results {
		mlen = max(mlen, len(r.desc))
	}
	for _, r := range results {
		present_result(r, mlen)
	}
	return nil
}

func host_entry_point(root *cli.Command) {
	sc := root.AddSubCommand(&cli.Command{
		Name:             "__benchmark_vt__",
		ShortDescription: "Run the benchmarks with a Go VT parser, and optionally the Go Screen, as the terminal",
		HelpText: "Runs the same benchmarks as benchmark.py does for the C parser and Screen, " +
			"with a terminal that uses the Go parser in tools/vt instead, reading from a pty. " +
			"The benchmark that sends images is not run unless asked for, as the Go Screen has no graphics.",
		Usage:  "[options] [optional benchmark to run ...]",
		Hidden: true,
		Run: func(cmd *cli.Command, args []string) (ret int, err error) {
			if err = cmd.GetOptionValues(&host_opts); err != nil {
				return 1, err
			}
			host_opts.Repetitions = max(1, host_opts.Repetitions)
			if len(args) == 0 {
				args = slices.DeleteFunc(benchmark_names(), func(x string) bool { return x == "images" })
			}
			for _, a := range args {
				if !slices.Contains(benchmark_names(), a) {
					return 1, fmt.Errorf("Unknown benchmark: %s, choose from: %s", a, strings.Join(benchmark_names(), ", "))
				}
			}
			if host_opts.ReadSize <= 0 {
				return 1, fmt.Errorf("The read size must be positive, not: %d", host_opts.ReadSize)
			}
			if host_opts.Scrollback < 0 {
				return 1, fmt.Errorf("The scrollback must not be negative, not: %d", host_opts.Scrollback)
			}
			if host_opts.Columns < 0 || host_opts.Columns > max_host_columns {
				return 1, fmt.Errorf("The number of columns must be between 0 and %d, not: %d", max_host_columns, host_opts.Columns)
			}
			if host_opts.Lines < 0 || host_opts.Lines > max_host_lines {
				return 1, fmt.Errorf("The number of lines must be between 0 and %d, not: %d", max_host_lines, host_opts.Lines)
			}
			if host_opts.Columns == 0 || host_opts.Lines == 0 {
				var size unix.Winsize
				if sz, err := tty.GetSize(int(os.Stdout.Fd())); err == nil {
					size = *sz
				}
				host_opts.resolve_screen_size(size)
			}
			run := run_host
			if host_opts.InMemory {
				run = run_in_memory
			}
			if err = run(args); err != nil {
				ret = 1
			}
			return
		},
	})
	sc.Add(cli.OptionSpec{Name: "--engine", Default: "screen", Type: "choices", Choices: "screen, noop", Help: "What handles the escape codes the parser finds: the Screen, or a handler that does nothing, to measure the parser alone"})
	sc.Add(cli.OptionSpec{Name: "--repetitions", Default: "500", Type: "int", Help: "The number of repetitions of each benchmark"})
	sc.Add(cli.OptionSpec{Name: "--scrollback", Default: "20000", Type: "int", Help: "The number of lines of scrollback of the Screen"})
	sc.Add(cli.OptionSpec{Name: "--columns", Default: "0", Type: "int", Help: "The width of the screen in cells, the width of the terminal this is run in, or 80, if zero"})
	sc.Add(cli.OptionSpec{Name: "--lines", Default: "0", Type: "int", Help: "The height of the screen in cells, the height of the terminal this is run in, or 25, if zero"})
	sc.Add(cli.OptionSpec{Name: "--cpu-profile", Help: "Write a CPU profile of the parser and the handler, which can be viewed with go tool pprof, to this file"})
	sc.Add(cli.OptionSpec{Name: "--in-memory", Type: "bool-set", Help: "Give the data to the parser from memory, without using a pty, measuring only the time the parser and the Screen take"})
	sc.Add(cli.OptionSpec{Name: "--read-size", Default: "1048576", Type: "int", Help: "The size of the buffer that the pty is read into while its contents are being parsed, in bytes"})
}
