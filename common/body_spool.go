package common

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
)

const bodySpoolMemoryBytes = 256 << 10
const bodySpoolTotalBytes int64 = 1 << 30

var bodySpoolReserved atomic.Int64

// BodySpoolWriter spills at 256 KiB, has an aggregate quota, and never falls
// back to unbounded memory on disk errors. Finish transfers ownership.
type BodySpoolWriter struct {
	ctx         context.Context
	limit, size int64
	memory      bytes.Buffer
	file        *os.File
	path        string
	closed      bool
}

func NewBodySpoolWriter(ctx context.Context, limit int64) *BodySpoolWriter {
	return &BodySpoolWriter{ctx: ctx, limit: limit}
}

func (w *BodySpoolWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, ErrStorageClosed
	}
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n := int64(len(p))
	if n > w.limit-w.size {
		return 0, ErrRequestBodyTooLarge
	}
	if bodySpoolReserved.Add(n) > bodySpoolTotalBytes {
		bodySpoolReserved.Add(-n)
		return 0, errors.New("request spool capacity exhausted")
	}
	w.size += n
	if w.file == nil && w.size > bodySpoolMemoryBytes {
		path, f, err := CreateDiskCacheFile(DiskCacheTypeBody)
		if err != nil {
			return 0, err
		}
		w.path, w.file = path, f
		if runtime.GOOS != "windows" {
			if err := os.Remove(path); err != nil {
				return 0, err
			}
		}
		if _, err = f.Write(w.memory.Bytes()); err != nil {
			return 0, err
		}
		w.memory.Reset()
	}
	if w.file != nil {
		return w.file.Write(p)
	}
	return w.memory.Write(p)
}

func (w *BodySpoolWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	bodySpoolReserved.Add(-w.size)
	w.memory.Reset()
	if w.file != nil {
		_ = w.file.Close()
		_ = os.Remove(w.path)
	}
	return nil
}

type quotaBodyStorage struct {
	BodyStorage
	reserved int64
	closed   atomic.Bool
}

func (s *quotaBodyStorage) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		bodySpoolReserved.Add(-s.reserved)
		return s.BodyStorage.Close()
	}
	return nil
}

func (w *BodySpoolWriter) Finish() (BodyStorage, error) {
	if w.closed {
		return nil, ErrStorageClosed
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	var storage BodyStorage
	if w.file != nil {
		if _, err := w.file.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		IncrementDiskFiles(w.size)
		storage = &spoolDiskStorage{file: w.file, path: w.path, size: w.size, reader: io.NewSectionReader(w.file, 0, w.size)}
		w.closed = true
		return storage, nil
	} else {
		storage = newMemoryStorage(w.memory.Bytes())
	}
	w.closed = true
	return &quotaBodyStorage{BodyStorage: storage, reserved: w.size}, nil
}

type spoolDiskStorage struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	size   int64
	reader *io.SectionReader
	refs   int
	closed bool
}

func (s *spoolDiskStorage) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrStorageClosed
	}
	return s.reader.Read(p)
}
func (s *spoolDiskStorage) Seek(off int64, whence int) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrStorageClosed
	}
	return s.reader.Seek(off, whence)
}
func (s *spoolDiskStorage) Size() int64  { return s.size }
func (s *spoolDiskStorage) IsDisk() bool { return true }
func (s *spoolDiskStorage) finish() {
	if s.closed && s.refs == 0 && s.file != nil {
		_ = s.file.Close()
		_ = os.Remove(s.path)
		s.file = nil
		DecrementDiskFiles(s.size)
		bodySpoolReserved.Add(-s.size)
	}
}
func (s *spoolDiskStorage) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.finish()
	return nil
}

type spoolReader struct {
	*io.SectionReader
	owner *spoolDiskStorage
	once  sync.Once
}

func (r *spoolReader) Close() error {
	r.once.Do(func() { r.owner.mu.Lock(); defer r.owner.mu.Unlock(); r.owner.refs--; r.owner.finish() })
	return nil
}
func (s *spoolDiskStorage) NewReader() (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrStorageClosed
	}
	s.refs++
	return &spoolReader{SectionReader: io.NewSectionReader(s.file, 0, s.size), owner: s}, nil
}
func (s *spoolDiskStorage) Bytes() ([]byte, error) {
	r, err := s.NewReader()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}
