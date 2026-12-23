This is version 0.11.0 of https://github.com/emmansun/base64 without its
benchmarks. It is under the license in the LICENSE file. The changes made to it
are:

* Decoding on arm64 rejects bytes from 0x80 on, instead of decoding all of them
  as if they were the letter A

* Decoding on amd64 with AVX512 VBMI rejects bytes from 0x80 on, instead of
  ignoring their highest bit

* Tests for the above in the invalid_input*_test.go files

* The Go files are formatted with gofmt and have Unix line endings
