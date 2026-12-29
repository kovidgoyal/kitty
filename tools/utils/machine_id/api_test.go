package machine_id

import (
	"fmt"
	"os"
	"testing"
)

var _ = fmt.Print

func TestMachineId(t *testing.T) {
	_, err := MachineId()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSystemId(t *testing.T) {
	const mid, boot_id = "0123456789abcdef0123456789abcdef", "11111111-2222-3333-4444-555555555555"
	// The same cases are used to test the Python version. An empty expected value means there is no system id.
	for _, x := range []struct {
		mid, boot_id string
		err          error
		expected     string
	}{
		{mid, boot_id, nil, "110bdfcc00c3d3f5d29fea619c6cacf7e75f4ae3a3d99dd1ef2474e205ebf029"},
		{mid, "", err_no_boot_id, "93b415e6bef2d88185abf43372a07e91d172e10d783b501ffba9a622513e3f19"},
		{mid, "", nil, ""},
		{mid, "", os.ErrNotExist, ""},
		{"", boot_id, nil, ""},
		{"", "", err_no_boot_id, ""},
		{"uninitialized", boot_id, nil, ""},
	} {
		if actual, err := system_id_for(x.mid, x.boot_id, x.err); actual != x.expected || (err == nil) != (x.expected != "") {
			t.Fatalf("Unexpected system id for %+v: %#v %v", x, actual, err)
		}
	}
	if sid, err := SystemId(); err != nil || len(sid) != 64 {
		t.Fatalf("Unexpected system id: %#v %v", sid, err)
	}
}
