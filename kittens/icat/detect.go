// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package icat

import (
	"errors"
	"fmt"
	"os"
	"time"

	shm "github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/images"
)

var _ = fmt.Print

// The transmission mediums and compression the terminal supports
type terminal_support struct {
	memory, verified_memory, files, verified_files, verified_temp_files, direct, zstd bool
}

func DetectSupport(timeout time.Duration) (ans terminal_support, err error) {
	temp_files_to_delete := make([]string, 0, 8)
	shm_files_to_delete := make([]shm.MMap, 0, 8)
	var direct_query_id, file_query_id, verified_file_query_id, verified_temp_file_query_id uint32
	var memory_query_id, verified_memory_query_id uint32
	var zstd_support graphics.ZstdSupport
	lp, e := loop.NewForSimpleInteraction()
	if e != nil {
		err = e
		return
	}
	print_error := func(format string, args ...any) {
		lp.Println(fmt.Sprintf(format, args...))
	}

	defer func() {
		if len(temp_files_to_delete) > 0 && transfer_by_file != supported {
			for _, name := range temp_files_to_delete {
				os.Remove(name)
			}
		}
		if len(shm_files_to_delete) > 0 && transfer_by_memory != supported {
			for _, name := range shm_files_to_delete {
				_ = name.Unlink()
			}
		}
	}()

	lp.OnInitialize = func() (string, error) {
		var iid uint32
		_, _ = lp.AddTimer(timeout, false, func(loop.IdType) error {
			return fmt.Errorf("Timed out waiting for a response from the terminal: %w", os.ErrDeadlineExceeded)
		})

		query := func(gc *graphics.GraphicsCommand, payload []byte) uint32 {
			iid += 1
			gc.SetAction(graphics.GRT_action_query).SetImageId(iid).SetDataWidth(1).SetDataHeight(1).SetFormat(graphics.GRT_format_rgb)
			_ = gc.WriteWithPayloadToLoop(lp, payload)
			return iid
		}
		g := func(t graphics.GRT_t, payload string) uint32 {
			g1 := &graphics.GraphicsCommand{}
			g1.SetTransmission(t).SetDataSize(uint64(len(payload)))
			return query(g1, utils.UnsafeStringToBytes(payload))
		}
		// a temporary file for one query, as the terminal removes it
		create_temp_file := func(gc *graphics.GraphicsCommand, verified bool) (name string, payload []byte, err error) {
			tf, err := images.CreateTempInRAM()
			if err != nil {
				return "", nil, err
			}
			defer tf.Close()
			temp_files_to_delete = append(temp_files_to_delete, tf.Name())
			payload, err = gc.WriteTemporaryFile(tf, []byte{1, 2, 3}, verified)
			return tf.Name(), payload, err
		}

		direct_query_id = g(graphics.GRT_transmission_direct, "123")
		tempfile_gc := &graphics.GraphicsCommand{}
		name, tempfile_payload, err := create_temp_file(tempfile_gc, false)
		if err == nil {
			// before the t=t query, which removes the file
			if payload, err := graphics.VerifiedFilePayload(name); err == nil {
				verified_file_query_id = g(graphics.GRT_transmission_verified_file, string(payload))
			}
			file_query_id = query(tempfile_gc, tempfile_payload)
			gc := &graphics.GraphicsCommand{}
			var payload []byte
			if _, payload, err = create_temp_file(gc, true); err == nil {
				verified_temp_file_query_id = query(gc, payload)
			}
		}
		if err != nil {
			print_error("Failed to create temporary file for data transfer, file based transfer is disabled. Error: %v", err)
		}
		for _, verified := range []bool{false, true} {
			gc := &graphics.GraphicsCommand{}
			sf, data, payload, err := gc.CreateSharedMemory("icat-*", 3, verified)
			if err != nil {
				var ens *shm.ErrNotSupported
				if !errors.As(err, &ens) {
					print_error("Failed to create SHM for data transfer, memory based transfer is disabled. Error: %v", err)
				}
				break
			}
			shm_files_to_delete = append(shm_files_to_delete, sf)
			copy(data, []byte{1, 2, 3})
			sf.Close()
			if verified {
				verified_memory_query_id = query(gc, payload)
			} else {
				memory_query_id = query(gc, payload)
			}
		}
		if err := zstd_support.WriteQueriesToLoop(lp, graphics.GraphicsCommand{}, iid+1); err != nil {
			return "", err
		}
		iid += graphics.NumOfZstdQueries
		lp.QueueWriteString("\x1b[c")

		return "", nil
	}

	lp.OnEscapeCode = func(etype loop.EscapeCodeType, payload []byte) (err error) {
		switch etype {
		case loop.CSI:
			if len(payload) > 3 && payload[0] == '?' && payload[len(payload)-1] == 'c' {
				lp.Quit(0)
				return nil
			}
		case loop.APC:
			g := graphics.GraphicsCommandFromAPC(payload)
			if g != nil {
				if zstd_support.HandleResponse(g) {
					ans.zstd = zstd_support.Supported()
					return
				}
				if g.ResponseMessage() == "OK" {
					switch g.ImageId() {
					case direct_query_id:
						ans.direct = true
					case file_query_id:
						ans.files = true
					case verified_file_query_id:
						ans.verified_files = true
					case verified_temp_file_query_id:
						ans.verified_temp_files = true
					case memory_query_id:
						ans.memory = true
					case verified_memory_query_id:
						ans.verified_memory = true
					}
				}
				return
			}
		}
		return
	}

	lp.OnKeyEvent = func(event *loop.KeyEvent) error {
		if event.MatchesPressOrRepeat("ctrl+c") {
			event.Handled = true
			print_error("Waiting for response from terminal, aborting now could lead to corruption")
		}
		if event.MatchesPressOrRepeat("ctrl+z") {
			event.Handled = true
		}
		return nil
	}

	err = lp.Run()
	if err != nil {
		return
	}
	ds := lp.DeathSignalName()
	if ds != "" {
		fmt.Println("Killed by signal: ", ds)
		lp.KillIfSignalled()
		return
	}

	return
}
