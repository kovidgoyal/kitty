package machine_id

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
)

const system_id_key = "tty-graphics-protocol-machine-id"

// Returned by read_boot_id() on platforms that do not have a boot id
var err_no_boot_id = errors.New("this platform does not have a boot id")

// The system id of the graphics protocol, which proves that a program is running on this computer. If there is an error
// it is not available and nothing must be accepted as proof. Matches system_id() in kitty/machine_id.py
var SystemId = sync.OnceValues(func() (string, error) {
	mid, err := MachineId()
	if err != nil {
		return "", fmt.Errorf("Failed to read the machine id with error: %w", err)
	}
	boot_id, err := read_boot_id()
	return system_id_for(mid, boot_id, err)
})

func system_id_for(mid, boot_id string, boot_id_err error) (string, error) {
	// Hashing a missing id would give a value that anyone can calculate. systemd uses uninitialized before the machine
	// id is generated.
	if mid == "" || mid == "uninitialized" {
		return "", errors.New("The machine id is not set")
	}
	switch {
	case errors.Is(boot_id_err, err_no_boot_id):
	case boot_id_err != nil:
		return "", fmt.Errorf("Failed to read the boot id with error: %w", boot_id_err)
	case boot_id == "":
		return "", errors.New("The boot id is empty")
	default:
		mid += ":" + boot_id
	}
	mac := hmac.New(sha256.New, []byte(system_id_key))
	mac.Write([]byte(mid))
	return hex.EncodeToString(mac.Sum(nil)), nil
}
