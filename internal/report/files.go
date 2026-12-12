package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/scan"
)

// FileRatio is not ZFS compressratio: sparse files and metadata affect it.
func FileRatio(n *scan.Node) *float64 {
	if n.Allocated == 0 {
		return nil
	}
	return new(float64(n.Apparent) / float64(n.Allocated))
}

type fileRow struct {
	Name      string   `json:"name"`
	Directory bool     `json:"directory"`
	Duplicate bool     `json:"duplicate_hardlink,omitempty"`
	Allocated int64    `json:"allocated"`
	Apparent  int64    `json:"apparent"`
	Ratio     *float64 `json:"approx_ratio"`
	Items     int      `json:"items"`
}

func fileSummary(n *scan.Node) fileRow {
	return fileRow{Text(n.Name), n.Dir, n.Duplicate, n.Allocated, n.Apparent, FileRatio(n), n.Items}
}

func ScanWarning(t *scan.Tree) string {
	msg := fmt.Sprintf("INCOMPLETE: partial totals · diagnostics: %d", t.ErrorCount)
	if t.StderrSample != "" {
		msg += " · " + Text(strings.TrimSpace(t.StderrSample))
	}
	return msg
}

func Files(w io.Writer, t *scan.Tree, jsonOutput bool) error {
	t.Root.Sort(false)
	rows := make([]fileRow, 0, 10)
	for _, n := range t.Root.Children[:min(10, len(t.Root.Children))] {
		rows = append(rows, fileSummary(n))
	}
	if jsonOutput {
		return json.NewEncoder(w).Encode(struct {
			Incomplete   bool          `json:"incomplete"`
			ErrorCount   int           `json:"error_count"`
			StderrSample string        `json:"stderr_sample"`
			Dataset      string        `json:"dataset"`
			GUID         string        `json:"guid"`
			Completed    time.Time     `json:"completed"`
			Duration     time.Duration `json:"duration_ns"`
			Total        fileRow       `json:"total"`
			Files        int           `json:"files"`
			Inodes       int           `json:"inodes"`
			RecordSize   *int64        `json:"recordsize"`
			Special      *int64        `json:"special_small_blocks"`
			Histogram    map[int64]int `json:"file_size_upper_bytes"`
			Top          []fileRow     `json:"top"`
		}{t.Incomplete, t.ErrorCount, t.StderrSample, t.Dataset, t.GUID, t.Completed, t.Duration, fileSummary(t.Root), t.Files, t.Inodes, t.RecordSize, t.Special, t.Histogram, rows})
	}
	out := bufio.NewWriter(w)
	if t.Incomplete {
		fmt.Fprintln(out, ScanWarning(t))
	}
	fmt.Fprintf(out, "%s  %d items, %d files, %d inodes in %s\n", Text(t.Dataset), t.Root.Items, t.Files, t.Inodes, t.Duration.Round(time.Millisecond))
	fmt.Fprintf(out, "Allocated %s  Apparent %s  Approx. ratio %s (hard links counted once)\n", Size(&t.Root.Allocated), Size(&t.Root.Apparent), Ratio(FileRatio(t.Root)))
	fmt.Fprintln(out, "  ALLOCATED    APPARENT    RATIO     ITEMS  TOP LEVEL")
	for _, r := range rows {
		name := r.Name
		if r.Directory {
			name += "/"
		} else if r.Duplicate {
			name += " [hard link]"
		}
		fmt.Fprintf(out, "%11s %11s %8s %9d  %s\n", Size(&r.Allocated), Size(&r.Apparent), Ratio(r.Ratio), r.Items, name)
	}
	return out.Flush()
}
