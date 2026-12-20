package openai

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/dto"
)

const responsesDeliveryMemoryLimit = 256 << 10
const responsesDeliveryMemoryEvents = 128
const responsesDeliveryRecordHeaderSize = 16

// The decoded Responses DTO is deliberately not retained. Its nested output
// may contain another copy of a large payload, while replay needs only the
// original event name and bytes. Crossing the memory budget spills the ordered
// backlog to a temporary file; it never changes the delivery deadline.
type responsesDeliveryBufferedEvent struct {
	eventType string
	data      string
}

type responsesDeliveryBuffer struct {
	memory     []responsesDeliveryBufferedEvent
	memorySize int
	file       *os.File
	path       string
	spoolSize  int64
}

func (b *responsesDeliveryBuffer) append(event dto.ResponsesStreamResponse, data string) error {
	size := len(event.Type) + len(data)
	if b.file == nil && len(b.memory) < responsesDeliveryMemoryEvents &&
		size <= responsesDeliveryMemoryLimit-b.memorySize {
		b.memory = append(b.memory, responsesDeliveryBufferedEvent{eventType: event.Type, data: data})
		b.memorySize += size
		return nil
	}
	if b.file == nil {
		if err := b.spill(); err != nil {
			return err
		}
	}
	recordSize, err := responsesDeliveryRecordSize(event.Type, data)
	if err != nil || b.spoolSize > math.MaxInt64-recordSize {
		return errors.New("responses delivery spool offset overflow")
	}
	// An incomplete append does not become part of the committed prefix. The
	// caller can keep this one event while replaying all preceding events later.
	if err := writeResponsesDeliveryRecord(b.file, event.Type, data); err != nil {
		truncateErr := b.file.Truncate(b.spoolSize)
		_, seekErr := b.file.Seek(b.spoolSize, io.SeekStart)
		return fmt.Errorf("responses delivery spool append failed: %w", errors.Join(err, truncateErr, seekErr))
	}
	b.spoolSize += recordSize
	return nil
}

func responsesDeliveryRecordSize(eventType, data string) (int64, error) {
	nameSize, dataSize := int64(len(eventType)), int64(len(data))
	if nameSize > math.MaxInt64-responsesDeliveryRecordHeaderSize-dataSize {
		return 0, errors.New("responses delivery spool record overflow")
	}
	return responsesDeliveryRecordHeaderSize + nameSize + dataSize, nil
}

func writeResponsesDeliveryRecord(file *os.File, eventType, data string) error {
	var header [responsesDeliveryRecordHeaderSize]byte
	binary.BigEndian.PutUint64(header[:8], uint64(len(eventType)))
	binary.BigEndian.PutUint64(header[8:], uint64(len(data)))
	if n, err := file.Write(header[:]); err != nil {
		return err
	} else if n != len(header) {
		return io.ErrShortWrite
	}
	for _, part := range []string{eventType, data} {
		if n, err := io.WriteString(file, part); err != nil {
			return err
		} else if n != len(part) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (b *responsesDeliveryBuffer) spill() error {
	file, err := os.CreateTemp(os.TempDir(), ".new-api-responses-buffer-*")
	if err != nil {
		return fmt.Errorf("responses delivery spool unavailable: %w", err)
	}
	path := file.Name()
	committed := false
	defer func() {
		if !committed {
			_ = file.Close()
			_ = os.Remove(path)
		}
	}()
	if err := file.Chmod(0600); err != nil {
		return fmt.Errorf("responses delivery spool permissions failed: %w", err)
	}
	// Unix keeps the open descriptor alive after unlink. The kernel releases
	// both contents and disk space on normal close or process death; a killed
	// gateway cannot leave customer response fragments in the temporary folder.
	// Windows does not allow removing this open file, so close removes its name.
	if runtime.GOOS != "windows" {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("responses delivery spool unlink failed: %w", err)
		}
	}
	var size int64
	for _, event := range b.memory {
		if err := writeResponsesDeliveryRecord(file, event.eventType, event.data); err != nil {
			return fmt.Errorf("responses delivery spool transfer failed: %w", err)
		}
		recordSize, err := responsesDeliveryRecordSize(event.eventType, event.data)
		if err != nil || size > math.MaxInt64-recordSize {
			return errors.New("responses delivery spool transfer overflow")
		}
		size += recordSize
	}
	b.file, b.path, b.spoolSize = file, path, size
	b.memory, b.memorySize = nil, 0
	committed = true
	return nil
}

// replay delivers a bounded reader for each raw event. The callback must read
// exactly size bytes (normally with io.CopyBuffer); the whole disk-backed event
// is never reallocated or decoded. A failed callback leaves cleanup to close.
func (b *responsesDeliveryBuffer) replay(write func(eventType string, data io.Reader, size int64) error) error {
	if b.file == nil {
		for _, event := range b.memory {
			reader := strings.NewReader(event.data)
			if err := write(event.eventType, reader, int64(reader.Len())); err != nil {
				return err
			}
			if reader.Len() != 0 {
				return errors.New("buffered response event was not completely replayed")
			}
		}
		b.memory, b.memorySize = nil, 0
		return nil
	}
	reader := io.NewSectionReader(b.file, 0, b.spoolSize)
	remaining := b.spoolSize
	for remaining > 0 {
		if remaining < responsesDeliveryRecordHeaderSize {
			return io.ErrUnexpectedEOF
		}
		var header [responsesDeliveryRecordHeaderSize]byte
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			return err
		}
		remaining -= responsesDeliveryRecordHeaderSize
		nameSize, dataSize := binary.BigEndian.Uint64(header[:8]), binary.BigEndian.Uint64(header[8:])
		if nameSize > uint64(remaining) || dataSize > uint64(remaining)-nameSize || nameSize > uint64(math.MaxInt) {
			return errors.New("responses delivery spool record length invalid")
		}
		name := make([]byte, int(nameSize))
		if _, err := io.ReadFull(reader, name); err != nil {
			return err
		}
		payload := &io.LimitedReader{R: reader, N: int64(dataSize)}
		if err := write(string(name), payload, int64(dataSize)); err != nil {
			return err
		}
		if payload.N != 0 {
			return errors.New("buffered response event was not completely replayed")
		}
		remaining -= int64(nameSize + dataSize)
	}
	return b.close()
}

func (b *responsesDeliveryBuffer) close() error {
	var closeErr, removeErr error
	if b.file != nil {
		closeErr = b.file.Close()
		b.file = nil
	}
	if b.path != "" {
		removeErr = os.Remove(b.path)
		if os.IsNotExist(removeErr) {
			removeErr = nil
		}
		if removeErr == nil {
			b.path = ""
		}
	}
	b.spoolSize, b.memorySize, b.memory = 0, 0, nil
	return errors.Join(closeErr, removeErr)
}
