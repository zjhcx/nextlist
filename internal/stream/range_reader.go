package stream

import (
	"bufio"
	"context"
	"io"
	"math"
	"math/bits"
	"os"
	"sync"
	"sync/atomic"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/mem"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	log "github.com/sirupsen/logrus"
)

const maxWindowTier = 12 // osPageSize << 0 .. osPageSize << 11 (e.g. 4 KiB .. 8 MiB)

var (
	osPageSize        = max(4096, os.Getpagesize())
	tieredWindowPools [maxWindowTier]sync.Pool
	fallbackLog       atomic.Uint64
)

func init() {
	for i := range tieredWindowPools {
		sz := osPageSize << i
		tieredWindowPools[i].New = func() any {
			return bufio.NewReaderSize(nil, sz)
		}
	}
}

func currentStreamWindowSize() int {
	p := conf.ActiveRuntimeProfile()
	if p.StreamWindowSize > 0 {
		return p.StreamWindowSize
	}
	return max(osPageSize, p.PageSize) * 64
}

func roundUpPow2Pages(n, pageSize int) int {
	if pageSize <= 0 {
		pageSize = osPageSize
	}
	if n <= pageSize {
		return pageSize
	}
	pages := (n + pageSize - 1) / pageSize
	if pages <= 1 {
		return pageSize
	}
	pow2Pages := 1 << bits.Len(uint(pages-1))
	return pow2Pages * pageSize
}

func selectStreamBufferSize(length int64, p conf.RuntimeProfile) int {
	pageSize := max(osPageSize, p.PageSize)
	maxWin := min(osPageSize<<(maxWindowTier-1), max(pageSize, p.StreamWindowSize))
	if length <= 0 || length >= int64(maxWin) {
		return maxWin
	}
	return min(maxWin, roundUpPow2Pages(int(length), pageSize))
}

func poolForWindowSize(bufSize int) *sync.Pool {
	pages := max(1, bufSize/osPageSize)
	tier := min(maxWindowTier-1, bits.TrailingZeros(uint(pages)))
	return &tieredWindowPools[tier]
}

func NewBufferedRangeReader(file io.ReaderAt, size int64) RangeReaderFunc {
	return func(ctx context.Context, r http_range.Range) (io.ReadCloser, error) {
		start, length := max(r.Start, 0), r.Length
		if size >= 0 {
			start = min(start, size)
			if length < 0 || length > size-start {
				length = size - start
			}
		} else if length < 0 {
			length = math.MaxInt64 - start
		}
		reader := &RateLimitReader{
			Ctx:     ctx,
			Limiter: ServerDownloadLimit,
			Reader:  io.NewSectionReader(file, start, length),
		}
		if length == 0 {
			return reader, nil
		}
		profile := conf.ActiveRuntimeProfile()
		minBuf := max(4096, profile.PageSize)
		bufSize := selectStreamBufferSize(length, profile)
		var growErr error
		for bufSize >= minBuf {
			if growErr = mem.MemoryGrowCheck(uint64(bufSize)); growErr == nil {
				break
			}
			bufSize >>= 1
		}
		if bufSize < minBuf {
			if n := fallbackLog.Add(1); n <= 3 || n%1000 == 0 {
				log.WithError(growErr).Warnf("range reader falling back to unbuffered reads (count: %d)", n)
			}
			return reader, nil
		}
		pool := poolForWindowSize(bufSize)
		buffer := pool.Get().(*bufio.Reader)
		buffer.Reset(reader)
		return &RateLimitReader{
			Ctx:    ctx,
			Reader: &bufferedRangeReader{buffer: buffer, pool: pool},
		}, nil
	}
}

// Each range owns its reader; callers close it after reading has stopped.
type bufferedRangeReader struct {
	buffer *bufio.Reader
	pool   *sync.Pool
}

func (r *bufferedRangeReader) Read(p []byte) (int, error) {
	if r.buffer == nil {
		return 0, io.ErrClosedPipe
	}
	return r.buffer.Read(p)
}

func (r *bufferedRangeReader) Close() error {
	if r.buffer != nil {
		r.buffer.Reset(nil)
		if r.pool != nil {
			r.pool.Put(r.buffer)
		}
		r.buffer = nil
		r.pool = nil
	}
	return nil
}
