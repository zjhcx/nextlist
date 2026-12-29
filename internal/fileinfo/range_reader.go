package fileinfo

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
)

const (
	// DefaultChunkSize is the aligned chunk size fetched per Range request.
	DefaultChunkSize = 64 * 1024
	// DefaultMaxReadBytes caps total network bytes fetched while inspecting one file.
	DefaultMaxReadBytes = 8 * 1024 * 1024
)

var (
	// ErrBudgetExceeded is returned when reading would exceed the configured byte budget.
	ErrBudgetExceeded = errors.New("fileinfo range read budget exceeded")
)

// RangeChunkReader adapts a model.RangeReaderIF into an io.Reader, io.ReaderAt,
// and io.ReadSeeker backed by an aligned in-memory chunk cache and a strict byte budget.
type RangeChunkReader struct {
	ctx       context.Context
	rr        model.RangeReaderIF
	size      int64
	chunkSize int64
	maxBytes  int64

	mu          sync.Mutex
	chunks      map[int64][]byte
	readBytes   int64
	pos         int64
	chunkFlight singleflight.Group[[]byte]
}

// NewRangeChunkReader creates a bounded, chunk-cached reader over rr.
func NewRangeChunkReader(ctx context.Context, rr model.RangeReaderIF, size int64, chunkSize int64, maxBytes int64) *RangeChunkReader {
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxReadBytes
	}
	if size < 0 {
		size = 0
	}
	return &RangeChunkReader{
		ctx:       ctx,
		rr:        rr,
		size:      size,
		chunkSize: chunkSize,
		maxBytes:  maxBytes,
		chunks:    make(map[int64][]byte),
	}
}

// Size returns the known total file size.
func (r *RangeChunkReader) Size() int64 {
	return r.size
}

// ReadBytes returns the total number of bytes fetched from the underlying RangeReaderIF.
func (r *RangeChunkReader) ReadBytes() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readBytes
}

// BudgetRemaining returns the remaining byte budget.
func (r *RangeChunkReader) BudgetRemaining() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	rem := r.maxBytes - r.readBytes
	if rem < 0 {
		return 0
	}
	return rem
}

var smallChunkKeys = func() [128]string {
	var keys [128]string
	for i := range keys {
		keys[i] = strconv.Itoa(i)
	}
	return keys
}()

func chunkFlightKey(chunkIdx int64) string {
	if chunkIdx >= 0 && chunkIdx < int64(len(smallChunkKeys)) {
		return smallChunkKeys[chunkIdx]
	}
	return strconv.FormatInt(chunkIdx, 10)
}

func (r *RangeChunkReader) getChunk(chunkIdx int64) ([]byte, error) {
	r.mu.Lock()
	if data, ok := r.chunks[chunkIdx]; ok {
		r.mu.Unlock()
		return data, nil
	}
	r.mu.Unlock()

	key := chunkFlightKey(chunkIdx)
	buf, err, _ := r.chunkFlight.Do(key, func() ([]byte, error) {
		r.mu.Lock()
		if data, ok := r.chunks[chunkIdx]; ok {
			r.mu.Unlock()
			return data, nil
		}
		start := chunkIdx * r.chunkSize
		if start >= r.size {
			r.mu.Unlock()
			return nil, io.EOF
		}
		length := r.chunkSize
		if start+length > r.size {
			length = r.size - start
		}
		if r.readBytes >= r.maxBytes {
			r.mu.Unlock()
			return nil, ErrBudgetExceeded
		}
		if r.readBytes+length > r.maxBytes {
			length = r.maxBytes - r.readBytes
		}
		r.mu.Unlock()

		if err := r.ctx.Err(); err != nil {
			return nil, err
		}

		rc, err := r.rr.RangeRead(r.ctx, http_range.Range{
			Start:  start,
			Length: length,
		})
		if err != nil {
			return nil, err
		}
		defer rc.Close()

		data := make([]byte, length)
		n, err := io.ReadFull(rc, data)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		data = data[:n]

		r.mu.Lock()
		r.readBytes += int64(len(data))
		// Only cache full chunk or EOF-terminated tail chunk so partial budget reads
		// don't poison later reads if budget were ever adjusted.
		if int64(len(data)) == r.chunkSize || start+int64(len(data)) >= r.size {
			if r.chunks == nil {
				r.chunks = make(map[int64][]byte, 4)
			}
			r.chunks[chunkIdx] = data
		}
		r.mu.Unlock()

		return data, nil
	})
	return buf, err
}

// ReadAt implements io.ReaderAt using aligned chunk fetches.
func (r *RangeChunkReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("fileinfo: negative offset")
	}
	if off >= r.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	total := 0
	for total < len(p) && off < r.size {
		chunkIdx := off / r.chunkSize
		inChunk := off % r.chunkSize
		chunk, err := r.getChunk(chunkIdx)
		if err != nil {
			if total > 0 && errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
		if inChunk >= int64(len(chunk)) {
			if total > 0 {
				return total, nil
			}
			return 0, io.EOF
		}
		n := copy(p[total:], chunk[inChunk:])
		total += n
		off += int64(n)
		if int64(len(chunk)) < r.chunkSize {
			if total < len(p) && off < r.size {
				// Short read from remote; continue only if more bytes remain.
				continue
			}
			break
		}
	}
	if total < len(p) && off >= r.size {
		return total, io.EOF
	}
	return total, nil
}

// Read implements io.Reader advancing the internal cursor.
func (r *RangeChunkReader) Read(p []byte) (int, error) {
	n, err := r.ReadAt(p, r.pos)
	r.pos += int64(n)
	return n, err
}

// Seek implements io.Seeker.
func (r *RangeChunkReader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.pos + offset
	case io.SeekEnd:
		next = r.size + offset
	default:
		return 0, errors.New("fileinfo: invalid whence")
	}
	if next < 0 {
		return 0, errors.New("fileinfo: negative position")
	}
	r.pos = next
	return next, nil
}

// ReadSlice fetches up to length bytes starting at offset.
// When the slice falls within a single chunk, it returns a read-only subslice
// of the cached chunk without allocating or copying.
func (r *RangeChunkReader) ReadSlice(offset int64, length int64) ([]byte, error) {
	if offset < 0 || offset >= r.size || length <= 0 {
		return nil, io.EOF
	}
	if offset+length > r.size {
		length = r.size - offset
	}
	chunkIdx := offset / r.chunkSize
	inChunk := offset % r.chunkSize
	if inChunk+length <= r.chunkSize {
		chunk, err := r.getChunk(chunkIdx)
		if err != nil {
			return nil, err
		}
		if inChunk >= int64(len(chunk)) {
			return nil, io.EOF
		}
		end := min(inChunk+length, int64(len(chunk)))
		return chunk[inChunk:end], nil
	}
	buf := make([]byte, length)
	n, err := r.ReadAt(buf, offset)
	if n > 0 && (err == nil || errors.Is(err, io.EOF)) {
		return buf[:n], nil
	}
	return nil, err
}
