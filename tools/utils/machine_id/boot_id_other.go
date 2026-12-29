//go:build !linux && !darwin && !freebsd

package machine_id

func read_boot_id() (string, error) {
	return "", err_no_boot_id
}
