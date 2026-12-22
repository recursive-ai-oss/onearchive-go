package zstd

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"sync"
)

// AutoJobSize, as the argument of WithJobSize, chooses the size of jobs from
// the window: four windows, at least 1 MiB and at most 16 MiB.
const AutoJobSize = -1

const (
	jobUnit    = maxBlockSize // job sizes are multiples of this
	maxJobSize = 1 << 30
	maxWorkers = 256
)

// WithJobSize cuts the content into jobs of n bytes, which are compressed
// independently, each with some of the content before it as history (see
// WithOverlapSize), so that several can run at once (see WithWorkers). The
// frame is one ordinary frame, a little larger than without jobs. n is rounded
// up to a multiple of 128 KiB and capped at 1 GiB; 0, the default, does not cut
// the content, and AutoJobSize picks a size. Content no longer than one job is
// compressed exactly as without jobs.
//
// The compressed bytes depend on the job size, never on the number of workers.
// A Writer holds a job for each worker before it compresses them, at most 1 GiB
// in all unless one job is larger.
func WithJobSize(n int) WriterOption {
	return func(c *writerConfig) {
		if n < AutoJobSize {
			c.invalid = errors.New("zstd: invalid job size " + strconv.Itoa(n))
		}
		c.jobSize = n
	}
}

// WithOverlapSize sets how many bytes before a job its matches may refer to.
// The default is an eighth of the window, at most 1 MiB; 0 gives each job no
// history, and more than the window means the window. It matters only with
// WithJobSize. Long-distance matching reaches the whole window whatever the
// overlap.
func WithOverlapSize(n int) WriterOption {
	return func(c *writerConfig) {
		if n < 0 {
			c.invalid = errors.New("zstd: negative overlap size " + strconv.Itoa(n))
		}
		c.overlap = n
	}
}

// WithWorkers sets how many jobs are compressed at once: 0, the default, means
// runtime.GOMAXPROCS. It matters only with WithJobSize and never changes the
// compressed bytes. Each worker has search tables of its own, which at the
// highest levels are hundreds of megabytes. Goroutines last only as long as the
// call that starts them.
func WithWorkers(n int) WriterOption {
	return func(c *writerConfig) {
		if n < 0 {
			c.invalid = errors.New("zstd: negative worker count " + strconv.Itoa(n))
		}
		c.workers = n
	}
}

// jobLength returns the job size for content of size bytes, -1 if unknown,
// dictionary included; 0 means no jobs.
func (c *writerConfig) jobLength(level int, size int64) int {
	n := c.jobSize
	switch {
	case n == 0:
		return 0
	case n == AutoJobSize:
		p := levelParams(level, size, c.windowLogFor(size))
		n = max(1<<20, 4<<min(int(p.windowLog), 22))
	case n > maxJobSize:
		return maxJobSize
	}
	return (n + jobUnit - 1) / jobUnit * jobUnit
}

func (c *writerConfig) workerCount() int {
	n := c.workers
	if n == 0 {
		n = runtime.GOMAXPROCS(0)
	}
	return min(n, maxWorkers)
}

// unknownRepeats stands for the repeat offsets at the start of a job, which are
// those the job before leaves behind: offsets beyond any a matcher uses, so
// that none is coded as a repeat until the job has coded its own.
var unknownRepeats = repeats{maxDistance + 2, maxDistance + 4, maxDistance + 6}

// job is a stretch of a frame's content compressed on its own.
type job struct {
	win   []byte        // the history, then from start the content
	start int           // where the content begins
	long  [][]longMatch // the long-distance matches of each block
	first bool          // the frame's first job: it alone uses the dictionary
	last  bool          // the frame's last block is this job's last

	out []byte
	err error
}

// runJobs appends the blocks for buf[pos:], cut into jobs, with buf[:pos] as
// history. The frame ends with them if final. e holds the frame's parameters,
// its checksum and its long-distance matcher; jobs have encoders of their own.
func (e *encoder) runJobs(ctx context.Context, dst, buf []byte, pos int, final bool) ([]byte, error) {
	if pos == len(buf) {
		if final {
			dst = appendBlockHeader(dst, blockRaw, 0, true)
		}
		return dst, ctx.Err()
	}
	var (
		jobs []*job
		wg   sync.WaitGroup
		busy = make(chan struct{}, e.cfg.workerCount())
	)
	for js := pos; js < len(buf); js += e.jobSize {
		end := min(js+e.jobSize, len(buf))
		j := &job{first: e.jobsDone == 0, last: final && end == len(buf)}
		lo := 0
		if !j.first {
			lo = max(e.dictEnd, js-e.history())
		}
		j.win, j.start = buf[lo:end:end], js-lo
		e.jobsDone++

		select {
		case busy <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		// The checksum and the long-distance matcher see the content in order.
		if e.cfg.checksum {
			e.sum.Write(buf[js:end])
		}
		if e.long != nil {
			for b := js; b < end; b += e.block {
				be := min(b+e.block, end)
				j.long = append(j.long, e.long.find(buf[:be:be], b, nil))
			}
		}
		jobs = append(jobs, j)
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.compressJob(ctx, j)
			<-busy
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return dst, err
	}
	for _, j := range jobs {
		if j.err != nil {
			return dst, j.err
		}
		dst = append(dst, j.out...)
	}
	return dst, nil
}

// history returns how many bytes before a job it needs.
func (e *encoder) history() int {
	if e.long != nil {
		return max(e.overlap, e.maxDist)
	}
	return e.overlap
}

// compressJob fills j.out. It only reads e.
func (e *encoder) compressJob(ctx context.Context, j *job) {
	w := encoders.Get().(*encoder)
	defer putEncoder(w)
	w.cfg = e.cfg
	w.cfg.checksum, w.cfg.longDistance = false, false
	if !j.first {
		w.cfg.dict = nil
	}
	w.p, w.window, w.block, w.maxDist, w.single = e.p, e.window, e.block, e.maxDist, e.single
	w.long = nil
	w.match.reset(w.p, w.maxDist)
	w.blocks.reset(w.cfg.dict)
	if j.first {
		if w.cfg.dict != nil {
			w.prime(j.win[:j.start])
		}
	} else {
		w.blocks.rep = unknownRepeats
		w.match.primeFrom(j.win, max(j.start-e.overlap, 0), j.start)
	}
	pos := j.start
	for i := 0; pos < len(j.win); i++ {
		if j.err = ctx.Err(); j.err != nil {
			return
		}
		end := min(pos+w.block, len(j.win))
		var long []longMatch
		if j.long != nil {
			long = j.long[i]
		}
		j.out = w.appendMatched(j.out, j.win[:end:end], pos, long, j.last && end == len(j.win))
		pos = end
	}
}
