package machine_id

import (
	"os"
	"strings"
)

func read_boot_id() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(data)), err
}
