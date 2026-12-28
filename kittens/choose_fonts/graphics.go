package choose_fonts

import (
	"fmt"
	"os"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/images"
)

var _ = fmt.Print

type image struct {
	id, image_number uint32
	current_file     string
}

func (i image) new_graphics_command() *graphics.GraphicsCommand {
	gc := &graphics.GraphicsCommand{}
	if i.id > 0 {
		gc.SetImageId(i.id)
	} else {
		gc.SetImageNumber(i.image_number)
	}
	return gc
}

type graphics_manager struct {
	main, bold, italic, bi, extra image
	lp                            *loop.Loop
	images                        [5]*image
	verified_files_supported      bool
	detection_file                string
}

// The image id of the query for support of t=F, large to not be one the
// terminal assigns to the images that only have numbers
const verified_files_query_id = 7891229

func (g *graphics_manager) initialize(lp *loop.Loop) {
	g.images = [5]*image{&g.main, &g.bold, &g.italic, &g.bi, &g.extra}
	g.lp = lp
	payload := []byte("123")
	buf := strings.Builder{}
	gc := &graphics.GraphicsCommand{}
	gc.SetImageNumber(7891230).SetTransmission(graphics.GRT_transmission_direct).SetDataWidth(1).SetDataHeight(1).SetFormat(
		graphics.GRT_format_rgb).SetDataSize(uint64(len(payload)))
	d := func() uint32 {
		im := gc.ImageNumber()
		im++
		gc.SetImageNumber(im)
		_ = gc.WriteWithPayloadTo(&buf, payload)
		return im

	}
	for _, img := range g.images {
		img.image_number = d()
	}
	g.query_verified_files(&buf)
	lp.QueueWriteString(buf.String())
}

// Without support for t=F, or if this fails, previews are sent with t=f
func (g *graphics_manager) query_verified_files(buf *strings.Builder) {
	tf, err := images.CreateTempInRAM()
	if err != nil {
		return
	}
	g.detection_file = tf.Name()
	_, err = tf.Write([]byte("123"))
	if cerr := tf.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return
	}
	payload, err := graphics.VerifiedFilePayload(g.detection_file)
	if err != nil {
		return
	}
	gc := &graphics.GraphicsCommand{}
	gc.SetAction(graphics.GRT_action_query).SetImageId(verified_files_query_id).SetTransmission(graphics.GRT_transmission_verified_file).SetDataWidth(1).SetDataHeight(1).SetFormat(
		graphics.GRT_format_rgb)
	_ = gc.WriteWithPayloadTo(buf, payload)
}

func (g *graphics_manager) clear_placements() {
	buf := strings.Builder{}
	for _, img := range g.images {
		if img.current_file == "" {
			continue
		}
		gc := img.new_graphics_command()
		gc.SetAction(graphics.GRT_action_delete)
		gc.SetDelete(utils.IfElse(img.id > 0, graphics.GRT_delete_by_id, graphics.GRT_delete_by_number))
		gc.WriteWithPayloadTo(&buf, nil)
	}
	g.lp.QueueWriteString(buf.String())
}

func (g *graphics_manager) display_image(slot int, path string, img_width, img_height int) {
	img := g.images[slot]
	if img.current_file != path {
		gc := img.new_graphics_command()
		gc.SetAction(graphics.GRT_action_transmit).SetDataWidth(uint64(img_width)).SetDataHeight(uint64(img_height))
		payload := gc.SetFile(path, g.verified_files_supported)
		gc.WriteWithPayloadToLoop(g.lp, payload)
		img.current_file = path
	}
	gc := img.new_graphics_command()
	gc.SetAction(graphics.GRT_action_display).SetCursorMovement(graphics.GRT_cursor_static)
	gc.WriteWithPayloadToLoop(g.lp, nil)
}

func (g *graphics_manager) on_response(gc *graphics.GraphicsCommand) (err error) {
	if gc.ImageId() == verified_files_query_id {
		g.verified_files_supported = gc.ResponseMessage() == "OK"
		return
	}
	if gc.ResponseMessage() != "OK" {
		return fmt.Errorf("Failed to load image with error: %s\n\nNote that the choose-fonts kitten does not work over SSH as it is meant to select a locally available font to use in kitty.", gc.ResponseMessage())
	}
	for _, img := range g.images {
		if img.image_number == gc.ImageNumber() {
			img.id = gc.ImageId()
			break
		}
	}
	return
}

func (g *graphics_manager) finalize() {
	if g.detection_file != "" {
		_ = os.Remove(g.detection_file)
	}
	buf := strings.Builder{}
	for _, img := range g.images {
		gc := img.new_graphics_command()
		gc.SetAction(graphics.GRT_action_delete)
		gc.SetDelete(utils.IfElse(img.id > 0, graphics.GRT_free_by_id, graphics.GRT_free_by_number))
		gc.WriteWithPayloadTo(&buf, nil)
	}
	g.lp.QueueWriteString(buf.String())
}
