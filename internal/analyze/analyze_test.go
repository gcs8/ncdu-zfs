package analyze

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func history(k int) *model.Dataset {
	d := &model.Dataset{Name: "tank", Props: model.Properties{}}
	for n := 1; n <= k; n++ {
		txg := int64(n)
		d.Snapshots = append(d.Snapshots, &model.Snapshot{
			Bookmark: model.Bookmark{Name: "tank@" + strconv.Itoa(n), CreateTXG: &txg},
			UserRefs: new(int64),
		})
	}
	return d
}

func TestBlockOwnership(t *testing.T) {
	d := history(4)
	d.Props["usedbysnapshots"] = model.Property{Value: "100"}
	// A block survives until its last owner goes away, including the live head.
	blocks := []struct {
		size   int64
		owners string
	}{{5, "1"}, {25, "12"}, {60, "234"}, {10, "4"}, {80, "34H"}}
	dry := func(_ context.Context, ds, first, last string) (int64, error) {
		if ds != "tank" || first != "1" {
			t.Fatal("not an oldest prefix")
		}
		n, _ := strconv.Atoi(last)
		var freed int64
		for _, b := range blocks {
			if strings.Trim(b.owners, "1234"[:n]) == "" {
				freed += b.size
			}
		}
		return freed, nil
	}
	c, err := Reclaim(t.Context(), d, dry, Options{Target: 30})
	if err != nil || c.Minimum.N != 2 || *c.Gap != 0 || len(c.Points) != 4 {
		t.Fatalf("%+v %v", c, err)
	}
	for j, want := range []int64{5, 25, 0, 70} {
		if *c.Points[j].Marginal != want {
			t.Errorf("wrong attribution: %+v", c.Points[j])
		}
	}
	*d.Snapshots[2].UserRefs = 1
	c, err = Reclaim(t.Context(), d, dry, Options{Target: 31})
	if err != nil || len(c.Points) != 2 || c.Minimum != nil || !strings.Contains(c.Blocker, "hold") || c.Gap != nil {
		t.Fatalf("crossed hold: %+v %v", c, err)
	}
}

func TestSampledTarget(t *testing.T) {
	d := history(1025)
	var calls atomic.Int32
	dry := func(_ context.Context, _, _, last string) (int64, error) {
		calls.Add(1)
		n, _ := strconv.ParseInt(last, 10, 64)
		if n >= 800 {
			n += 10000
		}
		return n, nil
	}
	c, err := Reclaim(t.Context(), d, dry, Options{Target: 301, Budget: 24, Threshold: 500})
	if err != nil {
		t.Fatal(err)
	}
	got := int(calls.Load())
	if got > 24 || len(c.Points) != got || c.Minimum.N != 301 || c.Points[0].N != 1 || c.Points[got-1].N != 1025 {
		t.Fatalf("lost target or exceeded budget: %+v", c)
	}
	calls.Store(0)
	search, err := Reclaim(t.Context(), d, dry, Options{SearchOnly: true, Target: 800})
	if err != nil || search.Minimum == nil || search.Minimum.N != 800 || calls.Load() > 12 {
		t.Fatalf("target bisection: %+v, %d calls: %v", search.Minimum, calls.Load(), err)
	}
	for _, p := range c.Points {
		if p.N == 800 && p.Marginal != nil && *p.Marginal == 10001 {
			return
		}
	}
	t.Fatal("large jump was not resolved")
}

func TestUnknownSpaceAndAllocationOverhead(t *testing.T) {
	p := model.Properties{
		"used":            {Value: "100"},
		"logicalused":     {Value: "60"},
		"usedbydataset":   {Value: "70"},
		"usedbysnapshots": {Value: "20"},
		"usedbychildren":  {Value: "0"},
	}
	d := &model.Dataset{Props: p}
	compress := func() Compression { return ReservationCache{}.Compress(d) }
	if Breakdown(p).Gap != nil || compress().Physical != nil {
		t.Fatal("missing reservation treated as zero")
	}
	p["usedbyrefreservation"] = model.Property{Value: "12"}
	c := compress()
	if *Breakdown(p).Gap != -2 || *c.Physical != 88 || c.Saved != nil || *c.Overhead != 28 {
		t.Fatal("hidden space mismatch or reservation counted as overhead")
	}
	d.Children = []*model.Dataset{{Props: model.Properties{
		"used": {Value: "0"}, "usedbyrefreservation": {Value: "0"},
	}}}
	if compress().Physical != nil {
		t.Fatal("missing child reservation treated as zero")
	}
}

func TestSpecialSizing(t *testing.T) {
	// Three 4K-bucket blocks with 1K excess: one or two are exactly
	// 4K. The two 512B blocks occupy a sector each.
	hist := []zfs.Bucket{
		{Size: 512, Physical: zfs.Distribution{Count: 2, Size: 1024}},
		{Size: 4096, Physical: zfs.Distribution{Count: 3, Size: 13312}},
	}
	p := mirrorPlan{sector: 4096, metadata: Range{8192, 12288}, oneCopy: 4096, fileMax: 16384}
	s, err := p.size(hist, 4096, 0, 1)
	if err != nil || s.Small != (Range{8192, 16384}) || s.Used != (Range{16384, 28672}) ||
		s.Usable != (Range{21846, 38230}) || s.Mirror2 != (Range{43692, 76460}) || s.Mirror3 != (Range{65538, 114690}) {
		t.Fatal(s, err)
	}
	triple, err := p.size(hist, 4096, 0, 3)
	if err != nil || triple.Small != (Range{8192, 3 * 16384}) || triple.Used != (Range{16384, 12288 + 3*16384}) {
		t.Fatal(triple, err)
	}
	nearLimit := p
	nearLimit.metadata.High = maxUsed - 2*16384
	if _, err := nearLimit.size(hist, 4096, 0, 3); err != errCapacity {
		t.Fatalf("unsafe copies multiplier: %v", err)
	}
	full, err := bucketBytes(hist[1], 8192, 4096)
	if err != nil || full != (Range{16384, 20480}) {
		t.Fatal(full, err)
	}
	p.fileMax = 0
	p.excludedMax = 16384
	p.excludedCount = 4
	s, err = p.size(hist, 4096, 0, 1)
	if err != nil || s.Used != p.metadata {
		t.Fatal("no plain files", s, err)
	}
}

func TestMetadataRouting(t *testing.T) {
	z := &zfs.ZDB{Classes: map[string]zfs.ClassUsage{"Dedup": {}}, Ganged: new(int64(1)), Deduped: new(int64(1)), Cloned: new(int64(1))}
	for _, name := range []string{"DMU dnode", "ZIL intent log", "DDT statistics", "other uint8[]", "other uint64[]", "other ZAP", "other", "deferred free", "zvol object"} {
		r := zfs.TypeRow{Type: name, BlockStats: zfs.BlockStats{Count: 1, PSize: 4096, ASize: 16384}}
		z.Types = append(z.Types, zfs.BlockType{TypeRow: r})
		z.Total.ASize += r.ASize
	}
	m, err := AnalyzeMetadata(z, zfs.Capture{Ashift: 12}, "zdb")
	// Only dnode, other ZAP, ZIL and DDT count in Metadata Total. On special:
	// dnode and other ZAP, plus possibly "other" and deferred frees, not ZIL or DDT.
	if err != nil || m.Computed != 4*16384 || m.Eligible != (Range{2 * 16384, 4 * 16384}) ||
		m.Footprint != (Range{2 * 4096, 12 * 4096}) || len(m.Warnings) != 4 || len(m.Notes) != 1 {
		t.Fatal(m, err)
	}
}

func parseZAPFixture(t *testing.T, name string) *zfs.ZDB {
	t.Helper()
	data, err := os.ReadFile("../../testdata/zdb/" + name)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zfs.ParseZDB(data)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func TestPausedScrubMetadata(t *testing.T) {
	z := parseZAPFixture(t, "paused-scrub.txt")
	if z.Metadata == nil || z.Metadata.ASize != 1_310_720 {
		t.Fatalf("unexpected Metadata Total: %+v", z.Metadata)
	}
	m, err := AnalyzeMetadata(z, zfs.Capture{Ashift: 9}, "zdb")
	if err != nil {
		t.Fatal(err)
	}
	if m.Computed != z.Metadata.ASize {
		t.Errorf("computed %d bytes, zdb reported %d", m.Computed, z.Metadata.ASize)
	}
}

func TestOtherZAPMetadata(t *testing.T) {
	z := parseZAPFixture(t, "other-zap.txt")
	m, err := AnalyzeMetadata(z, zfs.Capture{Ashift: 12}, "zdb")
	if err != nil {
		t.Fatal(err)
	}
	if m.Computed != 2203648 || m.Computed != m.Bytes || m.Eligible != (Range{2203648, 2314240}) || m.Sizing[0].Used != (Range{1179648, 5713920}) {
		t.Errorf("computed %d reported %d eligible %+v used %+v", m.Computed, m.Bytes, m.Eligible, m.Sizing[0].Used)
	}
	// 532480 leaf bytes plus 8192 indirect bytes, second only to dnodes.
	for _, ranking := range [][]Offender{m.BySize, m.ByCount} {
		if len(ranking) < 2 || ranking[1] != (Offender{"other ZAP", "", 540672, 35}) {
			t.Errorf("type ranking: %+v", ranking)
		}
	}
	for _, ranking := range [][]Offender{m.LevelsBySize, m.LevelsByCount} {
		if len(ranking) < 2 || ranking[1] != (Offender{"other ZAP", "L0", 532480, 34}) {
			t.Errorf("level ranking: %+v", ranking)
		}
	}
}

func TestMetadataBounds(t *testing.T) {
	p := mirrorPlan{sector: 4096}
	for _, name := range []string{"snapshot refcount tags", "deduplicated block", "dedup ditto"} {
		row := zfs.TypeRow{Type: name, BlockStats: zfs.BlockStats{Count: 1, PSize: 4096}}
		if err := p.account(row, specialMetadata); err != nil {
			t.Fatal(err)
		}
	}
	if p.metadata.Low != 9*4096 {
		t.Errorf("MOS minimum: %d", p.metadata.Low)
	}
	// One pending 16K block can account for at most one 4K entry.
	// At 16K exclude it entirely, without subtracting it twice.
	p = mirrorPlan{sector: 4096, fileMax: 8192}
	row := zfs.TypeRow{Type: "deferred free", BlockStats: zfs.BlockStats{Count: 1, PSize: 16384}}
	if err := p.account(row, possibleMetadata); err != nil {
		t.Fatal(err)
	}
	hist := []zfs.Bucket{
		{Size: 4096, Physical: zfs.Distribution{Count: 2, Size: 8192}},
		{Size: 16384, Physical: zfs.Distribution{Count: 1, Size: 16384}},
	}
	for threshold, want := range map[int64]int64{4096: 4096, 16384: 8192} {
		got, err := p.size(hist, threshold, 0, 1)
		if err != nil || got.Used.Low != want {
			t.Errorf("threshold %d: low %d, want %d: %v", threshold, got.Used.Low, want, err)
		}
	}
}
func TestRaidzPadding(t *testing.T) {
	// RAIDZ1, four wide: 32 sectors need 11 parity sectors plus one pad.
	d, q, p := raidz(4, 1, 12)
	if d != 32 || q != 11 || p != 1 {
		t.Fatal(d, q, p)
	}
}

func TestReclaimConcurrencyCapAndCancel(t *testing.T) {
	d := history(12)
	synctest.Test(t, func(t *testing.T) {
		var cur, peak atomic.Int32
		gate := make(chan struct{})
		dry := func(_ context.Context, _, _, last string) (int64, error) {
			n := cur.Add(1)
			defer cur.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			<-gate
			v, _ := strconv.ParseInt(last, 10, 64)
			return v * 1024, nil
		}
		done := make(chan Curve, 1)
		go func() {
			c, err := Reclaim(t.Context(), d, dry, Options{})
			if err != nil {
				t.Errorf("reclaim: %v", err)
			}
			done <- c
		}()
		synctest.Wait()
		if got := cur.Load(); got != 3 {
			close(gate)
			<-done
			t.Fatalf("cap=%d want 3", got)
		}
		close(gate)
		c := <-done
		if peak.Load() > 3 || len(c.Points) != 12 || c.Points[11].Reclaim != 12*1024 {
			t.Fatalf("cap=%d points=%d", peak.Load(), len(c.Points))
		}
	})
	boom := errors.New("probe failed")
	var sibCanceled atomic.Bool
	_, err := Reclaim(t.Context(), d, func(ctx context.Context, _, _, last string) (int64, error) {
		if last == "2" {
			return 0, boom
		}
		<-ctx.Done()
		sibCanceled.Store(true)
		return 0, ctx.Err()
	}, Options{})
	if !sibCanceled.Load() || !errors.Is(err, boom) {
		t.Fatalf("cancel=%v err=%v", sibCanceled.Load(), err)
	}
	// Sampled adaptive selection must match base's sequential walk (458-snapshot curve:
	// resolves point 455 and does not select 122).
	curve458 := history(458)
	got458, err := Reclaim(t.Context(), curve458, func(_ context.Context, _, _, last string) (int64, error) {
		n, _ := strconv.Atoi(last)
		extra := 0
		if n >= 455 {
			extra = 60
		}
		return int64(2*n+30*(n/5)+extra) << 20, nil
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	has455, has122 := false, false
	for _, p := range got458.Points {
		has455 = has455 || p.N == 455
		has122 = has122 || p.N == 122
	}
	if !has455 || has122 {
		t.Fatalf("sampled walk diverged from base: has455=%v has122=%v", has455, has122)
	}
	// ErrRecord from exclusive output collision must win over concurrent exit 1.
	recErrDir := filepath.Join(t.TempDir(), "rec-err")
	entered2 := make(chan struct{})
	recErr, err := runner.NewRecord(recErrDir, reclaimRunFunc(func(ctx context.Context, a []string) (runner.Result, error) {
		if strings.HasSuffix(a[len(a)-1], "%1") {
			<-entered2
			return runner.Result{Exit: 1, Stderr: []byte("dataset unavailable")}, nil
		}
		close(entered2)
		<-ctx.Done()
		return runner.Result{Exit: -1}, fmt.Errorf("%w: %w", runner.ErrTransport, ctx.Err())
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recErrDir, "0001.stdout"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Reclaim(t.Context(), history(2), zfs.Collector{Runner: recErr}.DryRun, Options{}); !errors.Is(err, runner.ErrRecord) {
		t.Fatalf("ErrRecord masked by concurrent exit 1: %v", err)
	}
	// Failing reclaim recordings must replay deterministically (0/200 divergence)
	// in both sequential replay mode and default Options{} mode.
	recReplayDir := filepath.Join(t.TempDir(), "rec-replay")
	var liveActive atomic.Int32
	allIn := make(chan struct{})
	recReplay, err := runner.NewRecord(recReplayDir, reclaimRunFunc(func(ctx context.Context, a []string) (runner.Result, error) {
		if liveActive.Add(1) == 3 {
			close(allIn)
		}
		<-allIn
		if strings.HasSuffix(a[len(a)-1], "%1") {
			return runner.Result{Exit: 1, Stderr: []byte("intended error")}, nil
		}
		<-ctx.Done()
		return runner.Result{Exit: -1}, fmt.Errorf("%w: %w", runner.ErrTransport, ctx.Err())
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	_, liveErr := Reclaim(t.Context(), history(9), zfs.Collector{Runner: recReplay}.DryRun, Options{})
	if liveErr == nil || !strings.Contains(liveErr.Error(), "intended error") {
		t.Fatalf("unexpected live error: %v", liveErr)
	}
	for _, seq := range []bool{true, false} {
		for i := range 200 {
			rp, err := runner.NewReplay(recReplayDir, false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = Reclaim(t.Context(), history(9), zfs.Collector{Runner: rp}.DryRun, Options{Sequential: seq})
			rp.Close()
			if err == nil || !strings.Contains(err.Error(), "intended error") || errors.Is(err, runner.ErrNotRecorded) {
				t.Fatalf("replay diverged (seq=%v iter=%d): %v", seq, i, err)
			}
		}
	}
	// Equal-rank ties (simultaneous exit 1 and user cancel) pick the lowest N in
	// both live and sequential replay, and sequential replay avoids ErrNotRecorded.
	for _, userCancel := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("tie-%v", userCancel))
		ctx, cancel := context.WithCancel(t.Context())
		var in atomic.Int32
		lateDone := make(chan struct{})
		rec, err := runner.NewRecord(dir, reclaimRunFunc(func(c context.Context, a []string) (runner.Result, error) {
			last := a[len(a)-1]
			if userCancel {
				if in.Add(1) == 3 {
					cancel()
				}
				<-c.Done()
				switch {
				case strings.HasSuffix(last, "%3"):
					close(lateDone)
				case strings.HasSuffix(last, "%1"):
					<-lateDone
				}
				return runner.Result{Exit: -1}, c.Err()
			}
			switch {
			case strings.HasSuffix(last, "%2"):
				defer close(lateDone)
				return runner.Result{Exit: 1, Stderr: []byte("two")}, nil
			case strings.HasSuffix(last, "%1"):
				<-lateDone
				return runner.Result{Exit: 1, Stderr: []byte("one")}, nil
			}
			<-c.Done()
			return runner.Result{Exit: -1}, c.Err()
		}), false)
		if err != nil {
			t.Fatal(err)
		}
		_, liveErr := Reclaim(ctx, history(9), zfs.Collector{Runner: rec}.DryRun, Options{})
		cancel()
		if liveErr == nil || !strings.HasPrefix(liveErr.Error(), "oldest 1:") {
			t.Fatalf("userCancel=%v live tie-break: %v", userCancel, liveErr)
		}
		rp, err := runner.NewReplay(dir, false)
		if err != nil {
			t.Fatal(err)
		}
		_, repErr := Reclaim(t.Context(), history(9), zfs.Collector{Runner: rp}.DryRun, Options{Sequential: zfs.IsReplay(rp)})
		rp.Close()
		if repErr == nil || repErr.Error() != liveErr.Error() || errors.Is(repErr, runner.ErrNotRecorded) {
			t.Fatalf("userCancel=%v replay=%v want=%v", userCancel, repErr, liveErr)
		}
	}
}

type reclaimRunFunc func(context.Context, []string) (runner.Result, error)

func (f reclaimRunFunc) Run(ctx context.Context, a []string) (runner.Result, error) { return f(ctx, a) }

func BenchmarkReclaimSampled50k(b *testing.B) {
	d := history(50000)
	dry := func(_ context.Context, _, _, last string) (int64, error) {
		n, _ := strconv.ParseInt(last, 10, 64)
		return n * 4096, nil
	}
	for b.Loop() {
		if _, err := Reclaim(b.Context(), d, dry, Options{Budget: 64}); err != nil {
			b.Fatal(err)
		}
	}
}
