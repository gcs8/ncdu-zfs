package runner

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/sharing"
)

const sharingBytes = 64 << 10

// Bind the inventory checks to the exact query. A histogram additionally
// needs an in-memory ticket from a successful -D, never cached JSON.
type sharingPlan struct {
	query   Inspection
	build   string
	backend Runner
	summary *sharingPlan
	at      time.Time
}

func (q Inspection) Sharing() bool { return q.share != nil }

func (q Inspection) PlanSharing(build, ratio, size string) (Inspection, error) {
	version := sharing.Version(build)
	if version == 0 {
		return Inspection{}, errors.New("sharing needs a known OpenZFS 2.1–2.3 build")
	}
	switch q.Flag {
	case "-T", "-TT":
		if version < 2 {
			return Inspection{}, errors.New("BRT unsupported on OpenZFS 2.1")
		}
	case "-D":
		if !sharing.ValidDedupRatio(ratio) {
			return Inspection{}, errors.New("unknown dedupratio; refresh inventory")
		}
	default:
		return Inspection{}, errDenied
	}
	// A ratio alone cannot bound the size of the DDT, even at 1.00x.
	if size != "" || version == 3 {
		n, err := strconv.ParseUint(size, 10, 64)
		if err != nil {
			return Inspection{}, errors.New("unknown dedup_table_size; refresh inventory")
		}
		if n > sharing.MaxBytes {
			return Inspection{}, errors.New("dedup_table_size exceeds 32 MiB; read refused")
		}
	}
	if q.share != nil || q.deep != nil || q.Objects != (Objects{}) || q.Leaf != (Leaf{}) {
		return Inspection{}, errDenied
	}
	q.share = &sharingPlan{query: q, build: build}
	_, err := q.Argv()
	return q, err
}

func (p *sharingPlan) matches(q Inspection) bool {
	q.share = nil
	return p != nil && q == p.query
}

func (q Inspection) Follows(summary Inspection, observed time.Time) bool {
	// RunEvidence stamps the result after ReadSharing issues the ticket.
	return q.share != nil && summary.share != nil && q.share.summary == summary.share && summary.share.matches(summary) &&
		!observed.Before(q.share.at) && !observed.After(time.Now())
}

// CheckHistogram uses the live -D ticket, not the time the histogram was read.
func (q Inspection) CheckHistogram() error {
	if q.Flag != "-DD" || q.share == nil || q.share.summary == nil {
		return errDenied
	}
	if age := time.Since(q.share.at); age < 0 || age > 5*time.Minute {
		return errors.New("DDT summary expired; rerun d (r on cached summary)")
	}
	return nil
}

// ReadSharing does not expose even a single raw row to the caller. A
// checkpoint in a fast-dedup log can contain checksum material at -D.
func (q Inspection) ReadSharing(ctx context.Context, r Runner) (*sharing.Report, Inspection, error) {
	var none Inspection
	a, err := q.Argv()
	if err != nil || q.share == nil {
		return nil, none, errDenied
	}
	if q.Flag == "-DD" {
		if q.share.backend != r {
			return nil, none, errDenied
		}
		if err := q.CheckHistogram(); err != nil {
			return nil, none, err
		}
	}
	d := sharing.Decoder{Flag: q.Flag, Version: sharing.Version(q.share.build)}
	budget := sharingBytes
	if _, err = q.inspect(ctx, r, a, d.Line, &budget, sharing.MaxLine); err != nil {
		return nil, none, err
	}
	report, err := d.Finish()
	if err != nil {
		return nil, none, err
	}
	if q.Flag == "-DD" {
		if err = report.Budget(); err != nil {
			return nil, none, err
		}
	}
	if q.Flag != "-D" || report.Budget() != nil {
		return report, none, nil
	}
	next := q.share.query
	next.Flag = "-DD"
	next.share = &sharingPlan{query: next, build: q.share.build, backend: r, summary: q.share, at: time.Now()}
	return report, next, nil
}
