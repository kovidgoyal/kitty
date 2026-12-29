package machine_id

import (
	"encoding/hex"

	"golang.org/x/sys/unix"
)

func read_boot_id() (string, error) {
	data, err := unix.SysctlRaw("kern.boot_id")
	return hex.EncodeToString(data), err
}
