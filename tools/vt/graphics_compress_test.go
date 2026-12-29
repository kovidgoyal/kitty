// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
	"testing"
	"time"
)

const compress_test_size = 160 // large enough for the buffer to be used again when removed

type compress_test struct {
	t *testing.T
	s *Screen
	p *Parser
}

func new_compress_test(t *testing.T) *compress_test {
	s, err := NewScreen(20, 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.CellWidth, s.CellHeight = 10, 20
	return &compress_test{t: t, s: s, p: new_test_parser(s)}
}

func (self *compress_test) transmit(keys string, data []byte) {
	self.p.Parse(graphics_command_with_data(fmt.Sprintf("q=2,s=%d,v=%d,%s", compress_test_size, compress_test_size, keys), data))
}

func (self *compress_test) stored(id uint32) cached_image_data {
	self.t.Helper()
	img := self.s.grman.img_by_client_id(id)
	if img == nil {
		self.t.Fatalf("No image: %d", id)
	}
	return self.s.grman.cache[image_and_frame{img.internal_id, img.root_frame.id}]
}

func (self *compress_test) pixels(id uint32) []byte {
	self.t.Helper()
	ans, err := self.stored(id).decode()
	if err != nil {
		self.t.Fatal(err)
	}
	return ans
}

func (self *compress_test) job() (ImageCompressionJob, bool) {
	return self.s.NextImageCompressionJob(time.Now().Add(time.Hour))
}

func (self *compress_test) compress_all() (num int) {
	for {
		job, ok := self.job()
		if !ok {
			return
		}
		self.s.StoreCompressedImage(job.Compress())
		num++
	}
}

func TestBackgroundImageCompression(t *testing.T) {
	const sz = compress_test_size
	rgba, rgb := gradient_pixels(sz, sz, 4, 1), gradient_pixels(sz, sz, 3, 2)
	noise := make([]byte, len(rgb))
	x := uint32(1)
	for i := range noise {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		noise[i] = byte(x)
	}
	st := new_compress_test(t)
	st.transmit("a=t,i=1", rgba)
	st.transmit("a=t,i=2,f=24", noise)
	// transient images and small ones are not compressed
	st.transmit("a=t,i=3,f=24,N=1", rgb)
	st.p.Parse(graphics_command_with_data("a=t,i=4,f=24,s=2,v=2,q=2", rgb[:12]))
	if _, ok := st.s.NextImageCompressionJob(time.Now().Add(-time.Hour)); ok {
		t.Fatal("A new image was offered for compression")
	}
	memory := st.s.ImageDataMemory()
	if n := st.compress_all(); n != 2 || st.s.HasImagesToCompress() {
		t.Fatalf("Unexpected number of jobs: %d", n)
	}
	if d := st.stored(1); d.encoding != image_zstd_planar || d.size != uint64(len(rgba)) {
		t.Fatalf("Not compressed: %d", d.encoding)
	}
	for id, want := range map[uint32][]byte{1: rgba, 2: noise, 3: rgb} {
		if !bytes.Equal(st.pixels(id), want) {
			t.Fatalf("The pixels of image %d changed", id)
		}
		if id != 1 && st.stored(id).encoding != image_raw {
			t.Fatalf("Image %d was compressed", id)
		}
	}
	if st.s.ImageDataMemory() >= memory-uint64(len(rgba))/2 {
		t.Fatalf("Memory was not saved: %d -> %d", memory, st.s.ImageDataMemory())
	}
	if !check_state_round_trip(t, "compressed in the background", 20, 6, 10, string(graphics_command_with_data(
		fmt.Sprintf("a=T,i=1,C=1,q=2,s=%d,v=%d", sz, sz), rgba))) {
		t.Fatal("not checked")
	}
}

// The results for images that have changed are not used, and the data of a job is not used for other images
func TestStaleImageCompression(t *testing.T) {
	const sz = compress_test_size
	a, b := gradient_pixels(sz, sz, 4, 1), gradient_pixels(sz, sz, 4, 100)
	st := new_compress_test(t)
	st.transmit("a=t,i=1", a)
	job, ok := st.job()
	if !ok {
		t.Fatal("No job")
	}
	st.transmit("a=t,i=1", b)
	st.transmit("a=t,i=2", b)
	if !bytes.Equal(job.data, a) {
		t.Fatal("The data of the job was overwritten")
	}
	st.s.StoreCompressedImage(job.Compress())
	if d := st.stored(1); d.encoding != image_raw || !bytes.Equal(st.pixels(1), b) {
		t.Fatal("A stale result was used")
	}

	// deleted images
	job, _ = st.job()
	st.p.Parse([]byte("\x1b_Ga=d,d=I,i=1,q=2\x1b\\\x1b_Ga=d,d=I,i=2,q=2\x1b\\"))
	st.s.StoreCompressedImage(job.Compress())
	if len(st.s.grman.cache) != 0 || st.s.HasImagesToCompress() {
		t.Fatal("Data of a deleted image remains")
	}

	// the pixels of frames that others are composed from are left as they are
	for _, job_first := range []bool{false, true} {
		st = new_compress_test(t)
		st.transmit("a=t,i=1", a)
		if job_first {
			job, _ = st.job()
		}
		st.p.Parse([]byte("\x1b_Ga=f,i=1,c=1,s=1,v=1,f=24,q=2;AAAA\x1b\\"))
		st.p.Parse([]byte("\x1b_Ga=c,i=1,r=1,c=2,w=1,h=1,q=2\x1b\\"))
		if job_first {
			st.s.StoreCompressedImage(job.Compress())
		}
		st.compress_all()
		if st.stored(1).encoding != image_raw {
			t.Fatalf("A frame that is composed from was compressed, job_first=%v", job_first)
		}
	}
}

// Deleting a frame decodes the frames it is drawn over, which are compressed again
func TestCompressionAfterFrameDeletion(t *testing.T) {
	const sz = compress_test_size
	st := new_compress_test(t)
	st.transmit("a=t,i=1", gradient_pixels(sz, sz, 4, 1))
	// parts of the image, as larger ones make a chain long enough that its pixels are kept
	for i := 2; i <= 3; i++ {
		st.p.Parse(graphics_command_with_data(fmt.Sprintf("a=f,i=1,c=%d,s=%d,v=%d,q=2", i-1, sz/2, sz/2), gradient_pixels(sz/2, sz/2, 4, byte(i*7))))
	}
	check_all_compressed := func(num_frames int) {
		t.Helper()
		st.compress_all()
		if len(st.s.grman.cache) != num_frames {
			t.Fatalf("Unexpected number of frames: %d", len(st.s.grman.cache))
		}
		for k, d := range st.s.grman.cache {
			if d.encoding == image_raw {
				t.Fatalf("The frame %d was not compressed", k.frame_id)
			}
		}
	}
	check_all_compressed(3)
	st.p.Parse([]byte("\x1b_Ga=d,d=f,i=1,r=2,q=2\x1b\\"))
	check_all_compressed(2)
}

// Jobs run while the screen is in use
//
//kitty:race
func TestImageCompressionWhileScreenIsUsed(t *testing.T) {
	const sz = compress_test_size
	a := gradient_pixels(sz, sz, 4, 1)
	st := new_compress_test(t)
	for i := range 4 {
		st.transmit("a=t,i=1", a)
		job, ok := st.job()
		if !ok {
			t.Fatal("No job")
		}
		result := make(chan CompressedImage)
		go func() { result <- job.Compress() }()
		st.transmit(fmt.Sprintf("a=t,i=%d", 1+i%2), gradient_pixels(sz, sz, 4, byte(i)))
		st.s.StoreCompressedImage(<-result)
	}
}

// Data sent with o=z is compressed again with zstd, unless that does not make it smaller
func TestRecompressionOfZlibImages(t *testing.T) {
	const sz = compress_test_size
	rgba := gradient_pixels(sz, sz, 4, 1)
	// random bytes with few values, which zlib compresses better than zstd does
	few_values := make([]byte, sz*sz*3)
	x := uint32(1)
	random := func() byte {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		return byte(x)
	}
	for i := range few_values {
		few_values[i] = random() & 3
	}
	// noise, so that zlib does not make it too small to be compressed again
	for i := range rgba {
		if i%4 != 3 {
			rgba[i] += random() & 3
		}
	}
	st := new_compress_test(t)
	compressed := map[uint32][]byte{1: zlib_compressed(t, rgba), 2: zlib_compressed(t, few_values)}
	for id, data := range compressed {
		if len(data) < min_size_to_compress_in_background {
			t.Fatalf("The data of image %d is too small to be compressed: %d", id, len(data))
		}
	}
	st.transmit("a=t,i=1,o=z", compressed[1])
	st.transmit("a=t,i=2,f=24,o=z", compressed[2])
	if n := st.compress_all(); n != 2 || st.s.HasImagesToCompress() {
		t.Fatalf("Unexpected number of jobs: %d", n)
	}
	if d := st.stored(1); d.encoding != image_zstd_planar || len(d.data) >= len(compressed[1]) || d.size != uint64(len(rgba)) {
		t.Fatalf("Not compressed again: %d %d >= %d", d.encoding, len(d.data), len(compressed[1]))
	}
	if d := st.stored(2); d.encoding != image_zlib || !bytes.Equal(d.data, compressed[2]) {
		t.Fatalf("The zlib data was replaced: %d", d.encoding)
	}
	for id, want := range map[uint32][]byte{1: rgba, 2: few_values} {
		if !bytes.Equal(st.pixels(id), want) {
			t.Fatalf("The pixels of image %d changed", id)
		}
	}
	if !check_state_round_trip(t, "compressed again in the background", 20, 6, 10, string(graphics_command_with_data(
		fmt.Sprintf("a=T,i=1,C=1,q=2,o=z,s=%d,v=%d", sz, sz), compressed[1]))) {
		t.Fatal("not checked")
	}
}
