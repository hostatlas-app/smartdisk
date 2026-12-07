// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"errors"
	"os"
	"sync"
	"unsafe"
)

// Align is the memory alignment O_DIRECT needs (the largest logical block
// size in use).
const Align = 4096

// DirectFile is a file opened with O_DIRECT, so reads and writes go to the
// disk and not to the page cache – like macOS' raw /dev/rdisk devices.
// O_DIRECT needs buffers aligned in memory; callers' buffers that are not
// go through an aligned bounce buffer. Offsets and lengths must be
// multiples of the block size, as on macOS.
type DirectFile struct {
	*os.File
	mu     sync.Mutex
	bounce []byte
	remove bool // remove the file on Close (benchmark scratch file)
}

// NewDirectFile wraps an O_DIRECT file.
func NewDirectFile(f *os.File, remove bool) *DirectFile { return &DirectFile{File: f, remove: remove} }

func aligned(p []byte) bool {
	return len(p) == 0 || uintptr(unsafe.Pointer(&p[0]))%Align == 0
}

// alignedBuf returns n bytes of memory aligned to Align.
func alignedBuf(n int) []byte {
	b := make([]byte, n+Align)
	off := int(-uintptr(unsafe.Pointer(&b[0])) & (Align - 1))
	return b[off : off+n]
}

func (f *DirectFile) buf(n int) []byte {
	if cap(f.bounce) < n {
		f.bounce = alignedBuf(n)
	}
	return f.bounce[:n]
}

// ReadAt reads at off.
func (f *DirectFile) ReadAt(p []byte, off int64) (int, error) {
	if aligned(p) {
		return f.File.ReadAt(p, off)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.buf(len(p))
	n, err := f.File.ReadAt(b, off)
	copy(p, b[:n])
	return n, err
}

// WriteAt writes at off.
func (f *DirectFile) WriteAt(p []byte, off int64) (int, error) {
	if aligned(p) {
		return f.File.WriteAt(p, off)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.buf(len(p))
	copy(b, p)
	return f.File.WriteAt(b, off)
}

// Close closes the file and removes a scratch file.
func (f *DirectFile) Close() error {
	err := f.File.Close()
	if f.remove {
		err = errors.Join(err, os.Remove(f.Name()))
	}
	return err
}
