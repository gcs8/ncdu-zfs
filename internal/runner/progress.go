package runner

import (
	"context"
	"fmt"
	"regexp"
	"sync/atomic"
)

// BlockProgress publishes only the latest formatted counters to the display.
// It belongs to one traversal, never to a Result or a recording.
type BlockProgress struct{ latest atomic.Pointer[string] }
type blockProgressKey struct{}

func WithBlockProgress(ctx context.Context, p *BlockProgress) context.Context {
	return context.WithValue(ctx, blockProgressKey{}, p)
}

func (p *BlockProgress) Status() string {
	if p != nil {
		if s := p.latest.Load(); s != nil {
			return *s
		}
	}
	return ""
}

// OpenZFS 2.1-2.3 zdb.c prints CR-prefixed redraws on stderr, even on a
// pipe. Wait for the next delimiter: a valid-looking prefix is not a line.
// Require the exact %5s / %4d padding and the eight trailing spaces.
var redraw = regexp.MustCompile(`^( {0,3})(0B|[1-9][0-9]{0,3}[BKMGTPE]|(?:[1-9]\.[0-9]{2}|[1-9][0-9]\.[0-9])[KMGTPE])` +
	` completed \(( {0,3})(0|[1-9][0-9]{0,19})MB/s\) estimated time remaining: ` +
	`(0|[1-9][0-9]{0,19})hr ([0-5][0-9])min ([0-5][0-9])sec {8}$`)

func (p *BlockProgress) update(line []byte) {
	m := redraw.FindSubmatch(line)
	if m == nil || len(m[1])+len(m[2]) != 5 || len(m[3])+len(m[4]) != max(4, len(m[4])) {
		return
	}
	status := fmt.Sprintf("zdb: %s done, %s MB/s, est. %sh%sm%ss left", m[2], m[4], m[5], m[6], m[7])
	p.latest.Store(&status)
}

type blockRedraw struct {
	progress *BlockProgress
	buf      [128]byte
	used     int
	active   bool
}

func (r *blockRedraw) Write(data []byte) (int, error) {
	for _, b := range data {
		switch {
		case b == '\r' || b == '\n':
			if r.active {
				r.progress.update(r.buf[:r.used])
			}
			r.used, r.active = 0, b == '\r'
		case r.used == len(r.buf):
			r.active = false
		case r.active:
			r.buf[r.used] = b
			r.used++
		}
	}
	return len(data), nil
}
