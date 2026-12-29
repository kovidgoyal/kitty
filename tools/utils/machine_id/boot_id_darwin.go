package machine_id

import "golang.org/x/sys/unix"

func read_boot_id() (string, error) {
	return unix.Sysctl("kern.bootsessionuuid")
}
