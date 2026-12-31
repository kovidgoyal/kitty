// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package ssh

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	shm "github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/shirou/gopsutil/v4/process"
)

var _ = fmt.Print

func fatal(err error) int {
	cli.ShowError(err)
	return 1
}

func trigger_ask(name string) int {
	term, err := tty.OpenControllingTerm()
	if err != nil {
		return fatal(err)
	}
	defer term.Close()
	_, err = term.WriteString("\x1bP@kitty-ask|" + name + "\x1b\\")
	if err != nil {
		return fatal(err)
	}
	return 0
}

// Remove the user@host that ssh itself adds to prompts, so that it is not
// mistaken for a part of the question, for example, the otp in hotpot.
func prompt_without_destination(msg string) string {
	if strings.HasPrefix(msg, "(") { // (user@host) prompt from server
		if _, after, found := strings.Cut(msg, ") "); found {
			return after
		}
	} else if strings.HasSuffix(msg, "'s password: ") { // user@host's password:
		return "password: "
	}
	return msg
}

func isPasswordPrompt(msg string) bool {
	q := strings.ToLower(prompt_without_destination(msg))
	if strings.Contains(q, "passphrase") {
		return false
	}
	return strings.Contains(q, "password")
}

func isOTPPrompt(msg string) bool {
	q := strings.ToLower(prompt_without_destination(msg))
	if strings.Contains(q, "passphrase") {
		return false
	}
	for _, x := range []string{
		"verification code", "one-time password", "one time password", "authenticator code", "authentication code",
		"two-factor", "2fa", "otp", "passcode",
	} {
		if strings.Contains(q, x) {
			return true
		}
	}
	return false
}

func parent_pid(pid int) (int, error) {
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return 0, err
	}
	ans, err := p.Ppid()
	return int(ans), err
}

// Whether the ssh process with the specified pid is the one that connects to
// the host the secrets are for. That one is a child of the kitten, while the ssh
// processes that connect to jump hosts, because of ProxyJump or ProxyCommand,
// inherit the same environment, but are descendants of another ssh. The text of
// the prompt cannot be used for this as it has the host name after aliases are
// resolved and is partly controlled by the server. When in doubt the answer is
// no, so that the user is asked instead.
func is_ssh_for_destination(ssh_pid int, kitten_pid string, parent_pid func(int) (int, error)) bool {
	expected, err := strconv.Atoi(kitten_pid)
	if err != nil || expected < 1 {
		return false
	}
	actual, err := parent_pid(ssh_pid)
	return err == nil && actual == expected
}

// The answer to the prompt from the secrets in cfg, if there is one
func autofill_response(msg string, cfg *Config, now time.Time) (string, bool) {
	// OTP must be checked first as "One-time password" is also a password prompt
	if cfg.Totp_secret != "" && isOTPPrompt(msg) {
		code, err := generateTOTP(cfg.Totp_secret, int64(cfg.Totp_digits), int64(cfg.Totp_period), now)
		return code, err == nil
	}
	if cfg.Password != "" && isPasswordPrompt(msg) {
		return cfg.Password, true
	}
	return "", false
}

func generateTOTP(secret string, digits, period int64, t time.Time) (string, error) {
	s := strings.ToUpper(strings.TrimSpace(secret))
	s = strings.ReplaceAll(s, " ", "")
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
	if err != nil {
		return "", fmt.Errorf("invalid TOTP secret: %w", err)
	}
	counter := uint64(t.Unix() / period)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(buf[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[off])&0x7f)<<24 | (uint32(sum[off+1])&0xff)<<16 | (uint32(sum[off+2])&0xff)<<8 | (uint32(sum[off+3]) & 0xff)
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	val := code % mod
	fmtstr := fmt.Sprintf("%%0%dd", digits)
	return fmt.Sprintf(fmtstr, val), nil
}

// There is nothing to answer, for example, when a hardware key has to be
// touched. ssh kills this process once that is done.
func show_until_killed(msg string) int {
	term, err := tty.OpenControllingTerm()
	if err != nil {
		return fatal(err)
	}
	defer term.Close()
	if _, err = term.WriteString(msg + "\r\n"); err != nil {
		return fatal(err)
	}
	for parent := os.Getppid(); os.Getppid() == parent; {
		time.Sleep(time.Second)
	}
	return 0
}

func RunSSHAskpass() int {
	msg := os.Args[len(os.Args)-1]
	prompt := os.Getenv("SSH_ASKPASS_PROMPT")
	if prompt == "none" {
		return show_until_killed(msg)
	}
	is_confirm := prompt == "confirm"
	q_type := "get_line"
	if is_confirm {
		q_type = "confirm"
	}
	is_fingerprint_check := strings.Contains(msg, "(yes/no/[fingerprint])")

	// Auto-fill from ssh.conf if configured
	if !is_confirm && !is_fingerprint_check {
		host := os.Getenv("KITTY_SSH_ASKPASS_HOST")
		user := os.Getenv("KITTY_SSH_ASKPASS_USER")
		if host != "" && is_ssh_for_destination(os.Getppid(), os.Getenv("KITTY_SSH_ASKPASS_PID"), parent_pid) {
			var overrides []string
			_ = json.Unmarshal([]byte(os.Getenv("KITTY_SSH_ASKPASS_OVERRIDES")), &overrides)
			if cfg, _, err := load_config(host, user, overrides); err == nil && cfg != nil {
				if err = resolve_secrets(cfg, false); err != nil {
					return fatal(err)
				}
				if response, ok := autofill_response(msg, cfg, time.Now()); ok {
					fmt.Println(response)
					return 0
				}
			}
		}
	}
	q := map[string]any{
		"message":     msg,
		"type":        q_type,
		"is_password": !is_fingerprint_check,
	}
	data, err := json.Marshal(q)
	if err != nil {
		return fatal(err)
	}
	data_shm, err := shm.CreateTemp("askpass-*", uint64(len(data)+32))
	if err != nil {
		return fatal(fmt.Errorf("Failed to create SHM file with error: %w", err))
	}
	defer data_shm.Close()
	defer func() { _ = data_shm.Unlink() }()

	data_shm.Slice()[0] = 0
	if err = shm.WriteWithSize(data_shm, data, 1); err != nil {
		return fatal(fmt.Errorf("Failed to write to SHM file with error: %w", err))
	}
	if err = data_shm.Flush(); err != nil {
		return fatal(fmt.Errorf("Failed to flush SHM file with error: %w", err))
	}
	trigger_ask(data_shm.Name())
	for {
		time.Sleep(50 * time.Millisecond)
		if data_shm.Slice()[0] == 1 {
			break
		}
	}
	data, err = shm.ReadWithSize(data_shm, 1)
	if err != nil {
		return fatal(fmt.Errorf("Failed to read from SHM file with error: %w", err))
	}
	response := ""
	if is_confirm {
		var ok bool
		err = json.Unmarshal(data, &ok)
		if err != nil {
			return fatal(fmt.Errorf("Failed to parse response data: %#v with error: %w", string(data), err))
		}
		response = "no"
		if ok {
			response = "yes"
		}
	} else {
		err = json.Unmarshal(data, &response)
		if err != nil {
			return fatal(fmt.Errorf("Failed to parse response data: %#v with error: %w", string(data), err))
		}
		if is_fingerprint_check {
			response = strings.ToLower(response)
			switch response {
			case "y":
				response = "yes"
			case "n":
				response = "no"
			}
		}
	}
	if response != "" {
		fmt.Println(response)
	}
	return 0
}
