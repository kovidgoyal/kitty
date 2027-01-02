// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package archive

import (
	"bytes"
	"compress/bzip2"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

var _ = fmt.Print

type Container int

const (
	// Not an archive
	NoContainer Container = iota
	Zip
	Rar
	Tar
)

type Compression int

const (
	Uncompressed Compression = iota
	Gzip
	Bzip2
	Xz
	Zstd
)

// What the data of a file is, the zero value for what is neither an archive nor compressed
type Type struct {
	Container Container
	// How all of the data is compressed, so Uncompressed for zip and RAR archives
	Compression Compression
}

// The largest window of zstd compressed data, as it is kept in memory
const max_zstd_window_size = 512 << 20

// How much compressed data is looked at to find out what it has, more than the largest block of bzip2
const max_detect_size = 2 << 20

var signatures = []struct {
	signature string
	kind      Type
}{
	{"PK\x03\x04", Type{Container: Zip}},
	// with no files in it
	{"PK\x05\x06", Type{Container: Zip}},
	{"Rar!\x1a\x07\x00", Type{Container: Rar}},
	{"Rar!\x1a\x07\x01\x00", Type{Container: Rar}},
	{"\x1f\x8b\x08", Type{Compression: Gzip}},
	// followed by the size of the blocks, and the signature of a block, or of the end, see signature_matches()
	{"BZh?1AY&SY", Type{Compression: Bzip2}},
	{"BZh?\x17\x72\x45\x38\x50\x90", Type{Compression: Bzip2}},
	{"\xfd7zXZ\x00", Type{Compression: Xz}},
	{"\x28\xb5\x2f\xfd", Type{Compression: Zstd}},
}

func signature_matches(data []byte, signature string) bool {
	for i := range min(len(data), len(signature)) {
		if signature[i] != '?' && signature[i] != data[i] {
			return false
		}
	}
	return true
}

type close_func func()

func (self close_func) Close() error { self(); return nil }

// Read the data, decompressed
func Decompress(r io.Reader, c Compression) (io.ReadCloser, error) {
	type reader struct {
		io.Reader
		io.Closer
	}
	switch c {
	case Gzip:
		return gzip.NewReader(r)
	case Bzip2:
		return io.NopCloser(bzip2.NewReader(r)), nil
	case Xz:
		ans, err := xz.NewReader(r)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(ans), nil
	case Zstd:
		// without concurrency it does not read r in another goroutine
		ans, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(max_zstd_window_size))
		if err != nil {
			return nil, err
		}
		return reader{ans, close_func(ans.Close)}, nil
	}
	return io.NopCloser(r), nil
}

// What the size bytes of data are. Only the start of them is looked at, as
// there can be any amount of compressed data that decompresses to nothing.
func Detect(data io.ReaderAt, size int64) Type {
	ans, _ := detect(io.NewSectionReader(data, 0, min(size, max_detect_size)), size <= max_detect_size)
	return ans
}

// What data is, which is the start of some data, or all of it, if complete is
// set, and whether more of it is needed to know
func DetectStart(data []byte, complete bool) (ans Type, is_partial bool) {
	if !complete && len(data) > 0 {
		for _, s := range signatures {
			if len(data) < len(s.signature) && signature_matches(data, s.signature) {
				return Type{}, true
			}
		}
		if len(data) < tar_block_size && len(data) > 262 && strings.HasPrefix(string(data[257:]), "ustar") {
			return Type{}, true
		}
	}
	return detect(bytes.NewReader(data), complete || len(data) >= max_detect_size)
}

func detect(r io.ReadSeeker, complete bool) (ans Type, is_partial bool) {
	head := make([]byte, tar_block_size)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		// reading the data reports the error
		return
	}
	head = head[:n]
	for _, s := range signatures {
		if n >= len(s.signature) && signature_matches(head, s.signature) {
			ans = s.kind
			break
		}
	}
	switch {
	case ans.Container != NoContainer:
		return
	case ans.Compression == Uncompressed:
		if is_tar_header(head) {
			ans.Container = Tar
		}
		return
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return Type{}, false
	}
	text := make([]byte, tar_block_size)
	n, err = read_decompressed(r, ans.Compression, text)
	switch {
	case is_tar_header(text[:n]):
		ans.Container = Tar
	case n == len(text) || errors.Is(err, io.EOF):
	case !complete:
		return Type{}, true
	case n == 0:
		// it only looks like it is compressed
		return Type{}, false
	}
	return
}

// Fill buf with the start of the decompressed data, err is io.EOF if that is all of it
func read_decompressed(r io.Reader, c Compression, buf []byte) (n int, err error) {
	defer func() {
		// the decompressors are given data that can be anything
		if p := recover(); p != nil {
			err = fmt.Errorf("decompressing failed: %v", p)
		}
	}()
	d, err := Decompress(r, c)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, err
	}
	defer d.Close()
	for n < len(buf) && err == nil {
		var m int
		m, err = d.Read(buf[n:])
		n += m
	}
	return
}
