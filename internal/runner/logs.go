package runner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

// Only a live -i issues an -ii plan. Neither the cache nor a caller can
// supply a parsed header, argument suffix or stream consumer.
type logPlan struct {
	query             Inspection
	backend           Runner
	host, build, guid string
	target            block.Target
	first             *logPlan
	at                time.Time
	creation          uint64
	header            *block.ZILHeader
}

func (p *logPlan) matches(q Inspection) bool { q.logs = nil; return q == p.query }
func (q Inspection) History() bool           { return q.Flag == block.CommandHistory || q.Flag == "-h" }
func (q Inspection) Logs() bool              { return q.logs != nil }
func (q Inspection) LogTarget() (block.Target, string) {
	if q.logs == nil {
		return block.Target{}, ""
	}
	return q.logs.target, q.logs.guid
}

func (q Inspection) PlanLog(ctx context.Context, r Runner, host, build, guid string, target block.Target) (Inspection, error) {
	var none Inspection
	if !block.LogBuild(build) {
		return none, errors.New("logs require OpenZFS 2.1.14, 2.2.2 or 2.3.9")
	}
	if q.logs != nil || q.deep != nil || q.share != nil || q.Objects != (Objects{}) || q.Leaf != (Leaf{}) {
		return none, errDenied
	}
	switch b := r.(type) {
	case *SSH:
		if b.host != host || q.Sudo && !b.sudo {
			return none, errDenied
		}
	case Local:
		if host != "" || q.Sudo && !b.Sudo {
			return none, errDenied
		}
	case *Local:
		if host != "" || q.Sudo && !b.Sudo {
			return none, errDenied
		}
	default:
		return none, ErrEvidenceMode
	}
	switch q.Flag {
	case "-i":
		if !decimalID(guid) || target.Build != build || !ValidDataset(target.Name) {
			return none, errDenied
		}
		// Share census dispatch checks, including numeric child refusal.
		base := q
		base.Flag = "-C"
		if _, err := base.ObjectRead(ctx, r, target, Selection{}); err != nil {
			return none, err
		}
	case "-h", block.CommandHistory:
		if target != (block.Target{}) || guid != "" {
			return none, errDenied
		}
	default:
		return none, errDenied
	}
	q.logs = &logPlan{query: q, backend: r, host: host, build: build, target: target, guid: guid}
	_, err := q.Argv()
	return q, err
}

// CheckLogBinding also runs after a read. Expiry gates admission only.
func (q Inspection) CheckLogBinding(r Runner) error {
	p := q.logs
	if p == nil || !p.matches(q) || p.backend != r || q.Flag == "-ii" && p.first == nil {
		return errDenied
	}
	return nil
}

// CheckIntentCounts uses the live -i ticket, never the age of cached counts.
func (q Inspection) CheckIntentCounts() error {
	if q.Flag != "-ii" || q.logs == nil || q.logs.first == nil {
		return errDenied
	}
	if age := time.Since(q.logs.at); age < 0 || age > 5*time.Minute {
		return errors.New("intent header expired; refresh z first")
	}
	return nil
}

func (q Inspection) ReadLog(ctx context.Context, r Runner) (*block.Logs, Inspection, error) {
	var none Inspection
	a, err := q.Argv()
	if err != nil {
		return nil, none, err
	}
	if err = q.CheckLogBinding(r); err != nil {
		return nil, none, err
	}
	if q.Flag == "-ii" {
		if err := q.CheckIntentCounts(); err != nil {
			return nil, none, err
		}
	}
	p := q.logs
	d := block.LogDecoder{Flag: q.Flag, Pool: q.Pool, Target: p.target, Build: p.build}
	budget := 4 << 20
	if q.History() {
		budget = block.MaxHistoryBytes
	}
	if _, err = q.inspect(ctx, r, a, d.Line, &budget, block.MaxCensusLine); err != nil {
		if q.History() && errors.Is(err, context.DeadlineExceeded) {
			return nil, none, fmt.Errorf("history incomplete, not cached: %w", err)
		}
		if errors.Is(err, block.ErrFrame) {
			err = errShape
		}
		return nil, none, err
	}
	result, err := d.Finish()
	if err != nil {
		return nil, none, errShape
	}
	switch q.Flag {
	case "-i":
		next := *p
		next.query.Flag = "-ii"
		next.first, next.at, next.creation = p, time.Now(), result.Intent.Creation
		if h := result.Intent.Header; h != nil {
			copyHeader := *h
			next.header = &copyHeader
		}
		plan := next.query
		plan.logs = &next
		return result, plan, nil
	case "-ii":
		if !q.MatchesHeader(result.Intent) {
			return nil, none, errors.New("intent header changed; refresh z first")
		}
	}
	return result, none, nil
}

// A changed header also invalidates any cached counts for this dataset.
func (q Inspection) MatchesHeader(v *block.Intent) bool {
	p := q.logs
	return p != nil && v != nil && v.Creation == p.creation &&
		(p.header == nil && v.Header == nil || p.header != nil && v.Header != nil && *p.header == *v.Header)
}

func (q Inspection) FollowsLog(header Inspection) bool {
	return q.logs != nil && q.Flag == "-ii" && header.logs != nil && q.logs.first == header.logs && header.logs.matches(header)
}
