// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

// Package pixelzstd implements the compression of the pixels of images with
// zstd, as used by o=s and o=p in the graphics protocol.
package pixelzstd

import (
	"fmt"
	"runtime"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// The values of the o key of a graphics command
const (
	// A zstd frame of the pixels
	Plain byte = 's'
	// A zstd frame of the pixels after Filter()
	Planar byte = 'p'
)

type Level = zstd.EncoderLevel

const (
	// Level 3 of zstd, for when something waits for the compressed data
	Default Level = zstd.SpeedDefault
	// Compresses more, and more slowly, for when nothing waits
	Better Level = zstd.SpeedBetterCompression
)

func new_encoder(level Level) func() *zstd.Encoder {
	return sync.OnceValue(func() *zstd.Encoder {
		// Every unit of concurrency has its own state, which uses a few MB
		ans, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(level), zstd.WithEncoderCRC(false),
			zstd.WithEncoderConcurrency(min(4, runtime.GOMAXPROCS(0))))
		if err != nil {
			panic(err) // the options are invalid
		}
		return ans
	})
}

var default_encoder, better_encoder = new_encoder(Default), new_encoder(Better)

var decoder = sync.OnceValue(func() *zstd.Decoder {
	// The output is limited to the capacity of the buffer it is written to, so
	// that a small amount of data cannot use a large amount of memory
	ans, err := zstd.NewReader(nil, zstd.WithDecodeAllCapLimit(true), zstd.WithDecoderConcurrency(0))
	if err != nil {
		panic(err) // the options are invalid
	}
	return ans
})

var scratch_buffers sync.Pool

func scratch_buffer(size int) *[]byte {
	if b, ok := scratch_buffers.Get().(*[]byte); ok && cap(*b) >= size {
		*b = (*b)[:size]
		return b
	}
	b := make([]byte, size)
	return &b
}

func compress(level Level, data []byte) []byte {
	e := default_encoder
	if level == Better {
		e = better_encoder
	}
	return e().EncodeAll(data, nil)
}

func compress_planar(level Level, data []byte, width, channels int) []byte {
	b := scratch_buffer(len(data))
	defer scratch_buffers.Put(b)
	Filter(*b, data, width, channels)
	return compress(level, *b)
}

const (
	// Images not larger than this are compressed both ways to find the better one
	max_size_to_try_both = 64 * 1024
	// The bands of rows that are used to choose for larger images
	num_of_sample_bands  = 8
	rows_per_sample_band = 8
)

// Whether the filter makes the data compress better, judging from some of its
// rows, as it does not for some flat images
func filter_helps(level Level, data []byte, width, channels int) bool {
	stride := width * channels
	height := len(data) / stride
	sample := make([]byte, 0, num_of_sample_bands*rows_per_sample_band*stride)
	for i := range num_of_sample_bands {
		y := i * (height - rows_per_sample_band) / (num_of_sample_bands - 1)
		sample = append(sample, data[y*stride:(y+rows_per_sample_band)*stride]...)
	}
	return len(compress_planar(level, sample, width, channels)) < len(compress(level, sample))
}

// Compress the pixels in data, which are rows of width pixels of channels bytes
// each, returning the value of the o key to use. ok is false if that does not
// make them smaller, in which case they are to be sent as they are. The filter
// is used only with 3 or 4 channels.
func Compress(data []byte, width, channels int, level Level) (ans []byte, encoding byte, ok bool) {
	stride := width * channels
	encoding = Plain
	switch {
	case (channels != 3 && channels != 4) || stride <= 0 || len(data) == 0 || len(data)%stride != 0:
		ans = compress(level, data)
	case len(data) <= max_size_to_try_both || len(data)/stride < num_of_sample_bands*rows_per_sample_band:
		ans = compress(level, data)
		if p := compress_planar(level, data, width, channels); len(p) < len(ans) {
			ans, encoding = p, Planar
		}
	case filter_helps(level, data, width, channels):
		ans, encoding = compress_planar(level, data, width, channels), Planar
	default:
		ans = compress(level, data)
	}
	if len(ans) >= len(data) {
		return nil, 0, false
	}
	return ans, encoding, true
}

// Decompress data to at most size bytes. The result is shorter if there is less
// data, in which case it is not unfiltered. width and channels are used only for
// Planar.
func Decompress(data []byte, size uint64, encoding byte, width, channels int) ([]byte, error) {
	if encoding != Planar {
		return decode(data, make([]byte, 0, size))
	}
	if (channels != 3 && channels != 4) || width <= 0 || size%uint64(width*channels) != 0 {
		return nil, fmt.Errorf("%d bytes are not rows of %d pixels of %d channels", size, width, channels)
	}
	b := scratch_buffer(int(size))
	defer scratch_buffers.Put(b)
	planes, err := decode(data, (*b)[:0:size])
	if err != nil {
		return nil, err
	}
	ans := make([]byte, len(planes))
	if uint64(len(planes)) == size {
		Unfilter(ans, planes, width, channels)
	}
	return ans, nil
}

// Decompress data into buf, without growing it
func decode(data, buf []byte) ([]byte, error) {
	ans, err := decoder().DecodeAll(data, buf)
	if err == nil && len(ans) > cap(buf) {
		err = zstd.ErrDecoderSizeExceeded
	}
	return ans, err
}
