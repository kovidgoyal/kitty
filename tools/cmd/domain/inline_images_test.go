// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/pixelzstd"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

func image_command(keys, payload string) string {
	return graphics_command_start + keys + ";" + base64.StdEncoding.EncodeToString([]byte(payload)) + string_terminator
}

// What a command that uses a file is replaced by, without its random handle
func file_command(keys, payload string) string {
	return private_command_start + test_token + "|f|" + strings.TrimPrefix(image_command(keys, payload), graphics_command_start)
}

func new_test_parser() *vt.Parser {
	p := vt.NewParser(vt.NoopHandler{})
	p.KeepUnfinished = true
	p.ImageCommandToken = test_token
	return p
}

// As window.handle_output() does it, with the output parsed by p
func feed(i *image_inliner, p *vt.Parser, data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	r := i.rewrite(data)
	p.Observer = r.observe
	p.Parse(data)
	return r.finish(p)
}

// That of the private commands in the tests
const test_token = "tk"

var file_handle_pat = regexp.MustCompile(`(@kitty-image\|tk\|[a-zF])[0-9a-f]{16}`)

func without_handles(x string) string { return file_handle_pat.ReplaceAllString(x, "$1") }

func TestInlineImages(t *testing.T) {
	large := strings.Repeat("0123456789abcdef", 1024)
	var noise bytes.Buffer // does not compress well
	for i := range 4096 {
		noise.WriteByte(byte(i * i >> 3))
	}
	var reads []string
	files := map[string]string{"small": "123456789012", "large": large, "noise": noise.String()}
	read := func(tt byte, name string, offset, size uint32, max_to_read uint64) ([]byte, bool) {
		reads = append(reads, fmt.Sprintf("%c:%s:%d:%d:%d", tt, name, offset, size, max_to_read))
		data, found := files[name]
		return []byte(data[:min(uint64(len(data)), max_to_read)]), found
	}
	run := func(chunks ...string) string {
		reads = nil
		i, p := image_inliner{read: read, token: test_token}, new_test_parser()
		ans := ""
		for _, c := range chunks {
			ans += string(feed(&i, p, []byte(c)))
		}
		return without_handles(ans + string(i.pending))
	}
	expect := func(got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("Unexpected output:\n%#v !=\n%#v", got, want)
		}
	}
	for _, x := range []struct{ data, want, read string }{
		{image_command("a=T,f=24,t=f,s=2,v=2,q=2", "small"), file_command("a=T,f=24,t=f,s=2,v=2,q=2,m=0", files["small"]), "f:small:0:0:12"},
		{image_command("t=s,O=3,s=1,v=3,S=12,i=7", "small"), file_command("t=s,s=1,v=3,i=7,m=0", files["small"]), "s:small:3:12:12"},
		{image_command("a=q,f=100,t=t,i=1", "small"), file_command("a=q,f=100,t=t,i=1,m=0", files["small"]), "t:small:0:0:400000000"},
		{image_command("f=100,t=F,i=1", "small"), file_command("f=100,t=F,i=1,m=0", files["small"]), "F:small:0:0:400000000"},
		{image_command("f=100,t=T,i=1", "small"), file_command("f=100,t=T,i=1,m=0", files["small"]), "T:small:0:0:400000000"},
		{image_command("f=100,t=S,i=1,O=3,S=12", "small"), file_command("f=100,t=S,i=1,m=0", files["small"]), "S:small:3:12:400000000"},
		// a file that cannot be read has no data
		{image_command("f=100,t=f,i=1", "missing"), file_command("f=100,t=f,i=1,m=0", ""), "f:missing:0:0:400000000"},
		// only the pixels are read, as the client refuses more
		{image_command("f=8,t=f,s=2,v=2", "small"), file_command("f=8,t=f,s=2,v=2,m=0", files["small"][:4]), "f:small:0:0:4"},
		// too short, which the client does not tell the program, even if it asks it to
		{image_command("f=24,t=f,s=2,v=3", "small"), file_command("f=24,t=f,s=2,v=3,m=0", files["small"]), "f:small:0:0:18"},
		{"\x1b_Gt=f,f=100;!!\x1b\\", file_command("t=f,f=100,m=0", ""), ""},
	} {
		data, want := "a\x1b[31m"+x.data+"b"+x.data+"\x1b", "a\x1b[31m"+x.want+"b"+x.want+"\x1b"
		expect(run(data), want)
		if x.read != "" {
			expect(strings.Join(reads, " "), x.read+" "+x.read)
		}
		for i := range data {
			expect(run(data[:i], data[i:]), want)
		}
		expect(run(strings.Split(data, "")...), want)
	}
	for _, x := range []string{
		"plain", "\x1b[m\x1b_", "\x1b_Ga=T,t=d,f=24;AAAA\x1b\\x", "\x1b_Ga=d\x1b\\", "\x1b_Gt=f;abc", "\x1b_@kitty-cmd{}\x1b\\",
		"\x1b_Gt=f;" + strings.Repeat("x", 2*max_file_graphics_command_size), "\x1b_G" + strings.Repeat("x", 2*max_file_graphics_command_size),
	} {
		expect(run(x), x)
		expect(run(strings.Split(x, "")...), x)
	}

	// chunks and compression
	handles := map[string]bool{}
	decode := func(output string) (first_keys string, data []byte) {
		t.Helper()
		commands := strings.Split(strings.TrimSuffix(output, string_terminator), string_terminator)
		for i, c := range commands {
			start := private_command_start + test_token + "|F|"
			if i == 0 {
				start = private_command_start + test_token + "|f|"
			}
			rest, found := strings.CutPrefix(c, start)
			if !found {
				t.Fatalf("Chunk %d does not start with %q: %q", i, start, c)
			}
			keys, payload, _ := strings.Cut(rest, ";")
			more := "m=1"
			if i == len(commands)-1 {
				more = "m=0"
			}
			if i == 0 {
				first_keys = strings.TrimSuffix(keys, ","+more)
			} else {
				expect(keys, "a=f,q=1,"+more)
			}
			if len(payload) > graphics_chunk_size {
				t.Fatalf("The chunk is too large: %d", len(payload))
			}
			d, err := base64.StdEncoding.DecodeString(payload)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, d...)
		}
		return
	}
	// all the chunks of a file have its handle, which is different for every file
	for range 2 {
		output := string(feed(&image_inliner{read: read, token: test_token}, new_test_parser(), []byte(image_command("a=t,i=1,t=f,f=100", "large"))))
		found := file_handle_pat.FindAllString(output, -1)
		if len(found) < 2 {
			t.Fatalf("Not sent in chunks: %d", len(found))
		}
		for _, h := range found {
			handles[h[len(h)-16:]] = true
		}
	}
	if len(handles) != 2 || handles[strings.Repeat("0", 16)] {
		t.Fatalf("Unexpected handles: %v", handles)
	}
	// only the chunks of frames repeat the action
	output := run(image_command("a=q,i=1,t=f,f=100", "large"))
	if strings.Count(output, "a=q") != 1 {
		t.Fatalf("The action of a query is repeated: %.200q", output)
	}
	keys, data := decode(run(image_command("a=f,q=1,t=f,f=32,s=64,v=64", "large")))
	keys, o, _ := strings.Cut(keys, ",o=")
	expect(keys, "a=f,q=1,t=f,f=32,s=64,v=64")
	data, err := pixelzstd.Decompress(data, uint64(len(large)), o[0], 64, 4)
	if err != nil {
		t.Fatal(err)
	}
	expect(string(data), large)
	for _, k := range []string{"a=f,q=1,f=100", "a=f,q=1,o=z,f=32,s=9,v=9"} {
		for _, name := range []string{"large", "noise"} {
			keys, data = decode(run(image_command(k+",t=f", name)))
			expect(keys, k+",t=f")
			expect(string(data), files[name])
		}
	}
}

// The files of programs are read, and removed, by the daemon when the client is on another computer
//
//kitty:race
func TestDomainInlineImages(t *testing.T) {
	d := run_daemon(t)
	c := d.connect(func(h *HelloArgs) { h.InlineImages = true })
	pixels := strings.Repeat("abcd", 12)
	token := "0123456789abcdef"
	contents := string(token_header(token)) + pixels
	m, err := shm.CreateTemp("kitty-domain-test-", uint64(len(contents)))
	if err != nil {
		t.Skipf("cannot create shared memory: %s", err)
	}
	name := m.Name()
	copy(m.Slice(), contents)
	_ = m.Close()
	defer func() { _ = shm.ShmUnlink(name) }()
	image := filepath.Join(t.TempDir(), "image")
	if err = os.WriteFile(image, []byte(pixels), 0o600); err != nil {
		t.Fatal(err)
	}
	encode := func(x string) string { return base64.StdEncoding.EncodeToString([]byte(x)) }
	uid, conn := c.run(`printf '\033_Ga=T,f=24,s=4,v=4,q=2,t=S,S=48;%s\033\\one' "$SHM"; printf '\033_Ga=T,f=24,s=4,v=4,q=2,t=f;%.4s' "$IMAGE"
read x; printf '%s\033\\two' "${IMAGE#????}"; read x`,
		func(a *NewWindowArgs) {
			a.Env = append(a.Env, "SHM="+encode(hex.EncodeToString([]byte(token))+":"+name), "IMAGE="+encode(image))
		})
	want := file_command("a=T,f=24,s=4,v=4,q=2,t=S,m=0", pixels)
	if got := without_handles(read_until(t, conn, "one")); got != want+"one" {
		t.Fatalf("Unexpected output: %#v", got)
	}
	eventually(t, "the shared memory to be removed", func() bool {
		m, err := shm.Open(name, 0)
		if err == nil {
			_ = m.Close()
		}
		return err != nil
	})
	eventually(t, "the start of the command", func() bool {
		w := d.find_window(uid)
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.parser.InGroundState()
	})
	want = file_command("a=T,f=24,s=4,v=4,q=2,t=f,m=0", pixels)
	// the start of the command is in the state
	conn, _ = c.attach(uid)
	write(t, conn, "\r")
	if got := without_handles(read_until(t, conn, "two")); !strings.Contains(got, want) || strings.Contains(got, graphics_command_start+"a=T,f=24") {
		t.Fatalf("Unexpected output: %#v", got)
	}
	if _, err = os.Stat(image); err != nil {
		t.Fatal(err)
	}
}

// The header of the files and shared memory objects of t=T and t=S
func token_header(token string) []byte {
	ans := make([]byte, 48, 64)
	copy(ans, "tty-graphics-protocol")
	return append(ans, token...)
}

// When no client is attached the daemon removes the files and objects, for the
// verified ones only when the program sent their token
//
//kitty:race
func TestDomainRemovesVerifiedImagesWhenDetached(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	const token, wrong = "0123456789abcdef", "0123456789abcdeX"
	contents := append(token_header(token), "abc"...)
	encode := func(x, name string) string {
		return base64.StdEncoding.EncodeToString([]byte(hex.EncodeToString([]byte(x)) + ":" + name))
	}
	create_shm := func() string {
		m, err := shm.CreateTemp("kitty-domain-test-", uint64(len(contents)))
		if err != nil {
			t.Skipf("cannot create shared memory: %s", err)
		}
		name := m.Name()
		copy(m.Slice(), contents)
		_ = m.Close()
		t.Cleanup(func() { _ = shm.ShmUnlink(name) })
		return name
	}
	create_file := func(name string) string {
		path := filepath.Join(t.TempDir(), "tty-graphics-protocol-"+name)
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	kept_shm, kept_file, removed_shm, removed_file := create_shm(), create_file("kept"), create_shm(), create_file("removed")
	dir := t.TempDir()
	start, done := filepath.Join(dir, "start"), filepath.Join(dir, "done")
	// the wrong ones first, so that they were processed when the others are gone
	script := `while [ ! -e "$START" ]; do sleep 0.02; done
printf '\033_Ga=t,f=24,s=1,v=1,q=2,t=S;%s\033\\\033_Ga=t,f=24,s=1,v=1,q=2,t=T;%s\033\\' "$A" "$B"
printf '\033_Ga=t,f=24,s=1,v=1,q=2,t=S;%s\033\\\033_Ga=t,f=24,s=1,v=1,q=2,t=T;%s\033\\' "$C" "$D"
: > "$DONE"; read x`
	uid, conn := c.run(script, func(a *NewWindowArgs) {
		a.Env = append(a.Env, "START="+start, "DONE="+done, "A="+encode(wrong, kept_shm), "B="+encode(wrong, kept_file),
			"C="+encode(token, removed_shm), "D="+encode(token, removed_file))
	})
	_ = conn.Close()
	eventually(t, "the client to be detached", func() bool {
		w := d.find_window(uid)
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.attached == nil
	})
	if err := os.WriteFile(start, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	shm_exists := func(name string) bool {
		r, err := shm.OpenReader(name)
		if err == nil {
			_ = r.Close()
		}
		return err == nil
	}
	file_exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	eventually(t, "the verified images to be removed", func() bool {
		return file_exists(done) && !shm_exists(removed_shm) && !file_exists(removed_file)
	})
	if !shm_exists(kept_shm) || !file_exists(kept_file) {
		t.Fatal("The image of a wrong token was removed")
	}
}

// A program must not be able to read files by having the daemon put their data
// into the query of a color, the reply to which has it
//
//kitty:race
func TestDomainNoImageDataInOtherCodes(t *testing.T) {
	d := run_daemon(t)
	c := d.connect(func(h *HelloArgs) { h.InlineImages = true })
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(path))
	_, conn := c.run(`printf '\033]21;\033_Gt=f,f=100;%s\033\\done' "$P"; read x`, func(a *NewWindowArgs) { a.Env = append(a.Env, "P="+encoded) })
	want := "\x1b]21;\x1b_Gt=f,f=100;" + encoded + string_terminator + "done"
	if got := read_until(t, conn, "done"); got != want {
		t.Fatalf("Unexpected output: %q", got)
	}
}

// The daemon ignores the private commands of programs, which would otherwise
// change its screen and so be sent, with the token, to the next client
//
//kitty:race
func TestDomainPrivateImageCommandsOfPrograms(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	command := private_command_start + "%s|b0000000000000000|s=1,v=1,i=7,f=24" + string_terminator
	script := ""
	for _, token := range []string{"", test_token, restore_image_command_token} {
		script += "printf '%s' '" + fmt.Sprintf(command, token) + "'; "
	}
	uid, conn := c.run(script + `printf done; read x`)
	read_until(t, conn, "done")
	w := d.find_window(uid)
	w.mu.Lock()
	defer w.mu.Unlock()
	if state := w.screen.WriteState(test_token); strings.Contains(state, "i=7") {
		t.Fatalf("The screen has the image: %q", state)
	}
}

func TestDomainImageCommandTokenIsChecked(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`read x`)
	defer func() { _ = conn.Close() }()
	for _, token := range []string{"a|b", "\x1b\\", strings.Repeat("a", 65)} {
		_, err := c.request_with_socket("attach", AttachArgs{Uid: uid, Size: test_size, ImageCommandToken: token}, nil)
		expect_code(t, err, err_bad_request)
		_, err = c.request_with_socket("new-window", NewWindowArgs{Group: "o", Argv: []string{"true"}, Size: test_size, ImageCommandToken: token}, nil)
		expect_code(t, err, err_bad_request)
	}
}

// Every client gets private commands with its own token, not that of the one
// that created the window
//
//kitty:race
func TestDomainImageCommandTokenOfClients(t *testing.T) {
	d := run_daemon(t)
	inline_images := func(h *HelloArgs) { h.InlineImages = true }
	c, viewer := d.connect(inline_images), d.connect()
	path := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// the unfinished upload of a frame to the screen that is not in use is in
	// the state as a private command, and the image from a file is sent as one
	uid, conn := c.run(`printf '\033_Ga=t,f=24,s=1,v=1,i=1,q=2;AAAA\033\\\033_Ga=f,i=1,f=24,s=1,v=1,m=1,q=2;AA\033\\\033[?1049h'; echo is-ready; read x; `+
		`printf '\033_Ga=T,f=24,s=1,v=2,q=2,t=f;%s\033\\' $(printf %s "$IMAGE" | base64 | tr -d '\n'); echo is-two; read x`,
		func(a *NewWindowArgs) { a.Env = append(os.Environ(), "IMAGE="+path) })
	read_until(t, conn, "is-ready")
	check := func(got, token string, verbs ...string) {
		t.Helper()
		for _, verb := range verbs {
			if !strings.Contains(got, private_command_start+token+"|"+verb) {
				t.Fatalf("No %s command with the token %s in: %q", verb, token, got)
			}
		}
		if strings.Count(got, private_command_start) != strings.Count(got, private_command_start+token+"|") {
			t.Fatalf("There are commands without the token %s in: %q", token, got)
		}
	}
	if err := c.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	conn, _ = c.attach(uid, func(a *AttachArgs) { a.ImageCommandToken = "controller" })
	got := read_until(t, conn, "is-ready")
	vconn, _ := viewer.attach(uid, read_only, func(a *AttachArgs) { a.ImageCommandToken = "viewer" })
	vgot := read_until(t, vconn, "is-ready")
	write(t, conn, "\n")
	check(got+read_until(t, conn, "is-two"), "controller", "c", "f")
	check(vgot+read_until(t, vconn, "is-two"), "viewer", "c", "f")
	_ = vconn.Close()

	if err := c.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	d.find_window(uid).write_input([]byte("\n"))
	eventually(t, "the program to end", d.find_window(uid).has_ended)
	conn, err := c.request_with_socket("run-again", AttachArgs{Uid: uid, Size: test_size, Reset: true, ImageCommandToken: "again"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got = read_until(t, conn, "is-ready")
	write(t, conn, "\n")
	check(got+read_until(t, conn, "is-two"), "again", "f")
}

// With harden_graphics_protocol the daemon does not read or remove the files of the unverified media, whether or not a
// client is attached, and tells the client what was used
//
//kitty:race
func TestDomainBlockedImages(t *testing.T) {
	d := run_daemon(t)
	c := d.connect(func(h *HelloArgs) { h.InlineImages = true })
	image := filepath.Join(t.TempDir(), "tty-graphics-protocol-image")
	if err := os.WriteFile(image, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(image))
	reply := "\x1b_Gi=1;EPERM:The transmission medium t=t is disabled, use t=T\x1b\\"
	uid, conn := c.run(`stty raw -echo; q() { printf '\033_Ga=q,i=1,f=24,s=1,v=1,t=t;%s\033\\' "$IMAGE"; }; q; echo one; read x; `+
		`q; dd bs=1 count=`+strconv.Itoa(len(reply))+` 2>/dev/null | tr '\033' E; printf '\033]2;finished\033\\'; read x`, func(a *NewWindowArgs) {
		a.Env = append(a.Env, "IMAGE="+encoded)
		a.Terminal.HardenGraphicsProtocol = new(true)
	})
	want := file_command("a=q,i=1,f=24,s=1,v=1,t=t,m=0", "")
	if got := without_handles(read_until(t, conn, "one")); !strings.HasPrefix(got, want) {
		t.Fatalf("Unexpected output: %#v", got)
	}
	// the setting of the last client is used when there is none
	if err := c.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	d.find_window(uid).write_input([]byte("\n"))
	eventually(t, "the program to get the reply", func() bool { return c.list()[0].Windows[0].Title == "finished" })
	conn, _ = c.attach(uid)
	read_until(t, conn, "EPERM:The transmission medium ")
	if _, err := os.Stat(image); err != nil {
		t.Fatal(err)
	}
}

// Once loading with the unverified media failed too often the daemon gives clients no data of their files, until the
// user resets the terminal
//
//kitty:race
func TestDomainUnverifiedImageLimit(t *testing.T) {
	d := run_daemon(t)
	c := d.connect(func(h *HelloArgs) { h.InlineImages = true })
	image := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(image, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	uid, conn := c.run(`stty raw -echo; q() { printf '\033_Ga=q,i=1,f=24,s=1,v=1,t=f;%s\033\\' "$1"; }; q "$IMAGE"; `+
		`i=0; while [ $i -lt 10 ]; do q "$MISSING"; i=$((i+1)); done; echo zero; read x; q "$IMAGE"; echo one; read x; q "$IMAGE"; echo two; read x`,
		func(a *NewWindowArgs) {
			a.Env = append(a.Env, "IMAGE="+base64.StdEncoding.EncodeToString([]byte(image)), "MISSING="+base64.StdEncoding.EncodeToString([]byte("/nonexistent/image")))
		})
	const keys = "a=q,i=1,f=24,s=1,v=1,t=f,m=0"
	with_data, without_data := file_command(keys, "abc"), file_command(keys, "")
	if got := without_handles(read_until(t, conn, "zero")); !strings.HasPrefix(got, with_data) || strings.Count(got, without_data) != 10 {
		t.Fatalf("Unexpected output: %#v", got)
	}
	write(t, conn, "\n")
	if got := without_handles(read_until(t, conn, "one")); !strings.Contains(got, without_data) || strings.Contains(got, with_data) {
		t.Fatalf("The file was used after too many failures: %#v", got)
	}
	if err := c.Request("reset-termios", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	write(t, conn, "\n")
	if got := without_handles(read_until(t, conn, "two")); !strings.Contains(got, with_data) {
		t.Fatalf("The file was not used after the user reset the terminal: %#v", got)
	}
}

// A client that does not say whether to block unverified images wants them blocked, even if an earlier one did not
func TestBlockingOfUnverifiedImages(t *testing.T) {
	s, err := vt.NewScreen(10, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := screen_host{Screen: s}
	for _, x := range []struct {
		info    string
		blocked bool
	}{
		{`{}`, true}, {`{"harden_graphics_protocol":false}`, false}, {`{"harden_graphics_protocol":true}`, true},
		{`{"harden_graphics_protocol":false}`, false}, {`{}`, true},
	} {
		var info TerminalInfo
		if err := json.Unmarshal([]byte(x.info), &info); err != nil {
			t.Fatal(err)
		}
		h.set_terminal(&info)
		if s.ImageFilePolicy.RequireVerified != x.blocked {
			t.Errorf("Unexpected blocking for %s: %v", x.info, s.ImageFilePolicy.RequireVerified)
		}
	}
}

func TestIndexGraphicsCommand(t *testing.T) {
	for _, data := range []string{
		"", "\x1b", "\x1b_", "\x1b_G", "a\x1b_Ga=T", "\x1b_x\x1b_G", "\x1b_\x1b_G", "\x1b\x1b_G",
		"snake_case\x1b[m_G", strings.Repeat("\x1b[31m_", 40) + "\x1b_G",
	} {
		if expected, actual := strings.Index(data, graphics_command_start), index_graphics_command([]byte(data)); expected != actual {
			t.Errorf("Failed for %q: expected: %d != actual: %d", data, expected, actual)
		}
	}
}

// The data of a file must only be put where the client takes it to be part of a
// graphics command, anything else can be sent back to the program
func TestInlineImagesOnlyInGraphicsCommands(t *testing.T) {
	var reads int
	read := func(byte, string, uint32, uint32, uint64) ([]byte, bool) {
		reads++
		return []byte("secret"), true
	}
	run := func(chunks ...string) string {
		reads = 0
		i, p := image_inliner{read: read, token: test_token}, new_test_parser()
		ans := ""
		for _, c := range chunks {
			ans += string(feed(&i, p, []byte(c)))
		}
		return without_handles(ans + string(i.pending))
	}
	check := func(data, want string, num_reads int) {
		t.Helper()
		chunkings := [][]string{{data}, strings.Split(data, "")}
		for i := range data {
			chunkings = append(chunkings, []string{data[:i], data[i:]})
		}
		for _, chunks := range chunkings {
			if got := run(chunks...); got != want || reads != num_reads {
				t.Fatalf("For %q with %d reads instead of %d:\n%q !=\n%q", chunks, reads, num_reads, got, want)
			}
		}
	}
	command := image_command("f=100,t=f", "file")
	replaced := file_command("f=100,t=f,m=0", "secret")
	// inside another escape code, which the first ST or BEL ends
	for _, start := range []string{"\x1b]21;", "\x1b]2;title", "\x1bP+q", "\x1b_x", "\x1b^", "\x1bX", "\x1b_Ga=d,"} {
		check(start+command, start+command, 0)
		// after it ends, commands are commands again
		check(start+command+command, start+command+replaced, 1)
	}
	// the ESC ends a CSI or other ESC code instead of starting a command
	for _, start := range []string{"\x1b[1;", "\x1b[?", "\x1b", "\x1b(", "\x1b#"} {
		check(start+command, start+command, 0)
	}
	check("\x1b[1m"+command, "\x1b[1m"+replaced, 1)
	check("\xc3"+command, "\xc3"+replaced, 1)
	// BEL also ends a command
	check(strings.TrimSuffix(command, string_terminator)+"\a.", replaced+".", 1)

	// A code that is too long is ignored from the same byte on by the client,
	// however either of them splits the output, so nothing is added to it
	long := strings.Repeat("1", 300*1024)
	for _, start := range []string{"\x1b]21;", "\x1b["} {
		check_long := func(chunks ...string) {
			t.Helper()
			i, p := image_inliner{read: read, token: test_token}, new_test_parser()
			got := ""
			for _, c := range chunks {
				got += string(feed(&i, p, []byte(c)))
			}
			if got = without_handles(got); got != start+long+replaced {
				t.Fatalf("Unexpected output for the code starting with %q: %q", start, got[max(0, len(got)-200):])
			}
		}
		check_long(start+long, command)
		check_long(start + long + command)
	}
}
