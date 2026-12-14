package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkReplay(b *testing.B) {
	r, err := NewReplay("../../testdata/lab-zfs-2.2.2/report", false)
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()
	args := []string{"zfs", "version"}
	for b.Loop() {
		if _, err := r.Run(b.Context(), args); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRecord256(b *testing.B) {
	dir := filepath.Join(b.TempDir(), "recording")
	e := entry{Argv: []string{"zfs", "destroy", "-nvp", "tank/data@first%last"}}
	for b.Loop() {
		r, err := NewRecord(dir, nil, false)
		if err != nil {
			b.Fatal(err)
		}
		for range 256 {
			if err := r.save(e, Result{}); err != nil {
				b.Fatal(err)
			}
		}
		r.Close()
		b.StopTimer()
		if err := os.RemoveAll(dir); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}
