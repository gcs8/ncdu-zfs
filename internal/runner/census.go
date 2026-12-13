package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

// CensusRead is a sealed -d plan. Only a successful count can authorize
// one of the larger modes, never an estimate supplied by a caller or disk.
type CensusRead struct {
	source ObjectRead
	header block.Header
	at     time.Time
	lists  bool
	ready  bool
}

func (q Inspection) CensusRead(ctx context.Context, r Runner, target block.Target) (CensusRead, error) {
	p, err := q.ObjectRead(ctx, r, target, Selection{})
	if err != nil {
		return CensusRead{}, err
	}
	return CensusRead{source: p}, nil
}

func (p CensusRead) Command() []string {
	if p.source.backend == nil {
		return nil
	}
	// Reuse the validated objset dispatch including the root slash. Never
	// pass object operands, even for zvols: they suppress list summaries.
	s := p.source
	s.ids = nil
	a := s.Commands()[0]
	i := len(a) - 2
	switch {
	case p.at.IsZero():
		a[i] = "-d"
	case p.lists:
		a[i] = "-ddd"
	}
	return a
}

func (p CensusRead) Count(ctx context.Context) (CensusRead, block.Header, error) {
	var empty CensusRead
	if p.source.backend == nil || !p.at.IsZero() {
		return empty, block.Header{}, errDenied
	}
	remap := false
	visit := func(line []byte) error {
		if len(line) == 0 {
			return nil
		}
		if p.header.Creation != 0 {
			if !remap && bytes.Equal(line, []byte("ds_remap_deadlist:")) {
				remap = true
				return nil
			}
			return block.ErrFrame
		}
		var err error
		p.header, err = p.source.target.Count(line)
		return err
	}
	budget := block.MaxCensusLine
	if _, err := p.source.q.inspect(ctx, p.source.backend, p.Command(), visit, &budget, block.MaxCensusLine); err != nil {
		return empty, block.Header{}, err
	}
	if p.header.Creation == 0 {
		return empty, block.Header{}, block.ErrFrame
	}
	p.at = time.Now()
	return p, p.header, nil
}

func (p CensusRead) Detail(lists bool) (CensusRead, error) {
	if p.at.IsZero() || time.Since(p.at) > 5*time.Minute {
		return CensusRead{}, errors.New("object count expired; refresh with r")
	}
	if p.header.Objects > block.MaxCensus {
		return CensusRead{}, fmt.Errorf("%d objects exceed %d limit; inspect a smaller dataset", p.header.Objects, block.MaxCensus)
	}
	p.lists = lists
	p.ready = true
	return p, nil
}

func (p CensusRead) Read(ctx context.Context) (*block.Census, error) {
	if !p.ready {
		return nil, errDenied
	}
	if _, err := p.Detail(p.lists); err != nil {
		return nil, err
	}
	d := block.CensusDecoder{Target: p.source.target, Expected: p.header, Lists: p.lists}
	budget := 12 << 20
	_, err := p.source.q.inspect(ctx, p.source.backend, p.Command(), d.Line, &budget, block.MaxCensusLine)
	if err != nil {
		return nil, err
	}
	return d.Finish()
}
