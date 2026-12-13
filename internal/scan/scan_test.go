package scan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestWalkRecords(t *testing.T) {
	names := []string{"/tank", "/tank/dir", "/tank/dir/- \t\nλ\xff", "/tank/link", "/tank/child"}
	var linux, bsd strings.Builder
	for i, meta := range []string{"1 1 2 d 4 1", "1 2 2 d 2 1", "1 3 2 f 2000 1", "1 3 2 f 2000 1", "9 4 1 d 100 2"} {
		meta += " 123"
		fmt.Fprintf(&linux, "%s %s\x00", meta, names[i])
		fmt.Fprintln(&bsd, strings.NewReplacer(" d ", " 40755 ", " f ", " 100644 ").Replace(meta))
	}
	for osName, raw := range map[string]string{"Linux": linux.String(), "FreeBSD": "5\n" + bsd.String() + strings.Join(names, "\x00") + "\x00"} {
		t.Run(osName, func(t *testing.T) {
			p := Plan{OS: osName, Mount: "/tank"}
			tree, err := p.parse(t.Context(), strings.NewReader(raw), 5)
			if err != nil {
				t.Fatal(err)
			}
			root := tree.Root
			if root.Items != 3 || root.Allocated != 1536 || root.Apparent != 2006 || tree.Files != 1 || root.Children[0].Children[0].Name != "- \t\nλ\xff" {
				t.Fatalf("bad totals/names: %+v", root)
			}
			if _, err := p.parse(t.Context(), strings.NewReader(raw), 4); !errors.Is(err, ErrLimit) {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := p.parse(ctx, strings.NewReader(raw), 5); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if _, err := p.parse(t.Context(), strings.NewReader(raw[:len(raw)-1]), 5); err == nil {
				t.Fatal("accepted truncated record")
			}
		})
	}
}

func TestVanishedMidBatch(t *testing.T) {
	// FreeBSD retried [dir, vanished, .zfs] as singletons. The next
	// successful batch must not consume a missing row or shift the names.
	raw := "1\n1 1 2 40755 4 1 123\n/tank\x00" +
		"1\n1 2 2 40755 2 1 123\n/tank/dir\x00" +
		"1\n1 4 1 100644 17 1 123\n/tank/dir/.zfs\x00" +
		"2\n1 5 1 100644 41 2 123\n1 6 1 100644 81 4 123\n/tank/a\x00/tank/b\x00"
	p := Plan{OS: "FreeBSD", Mount: "/tank"}
	tree, err := p.parse(t.Context(), strings.NewReader(raw), 5)
	if err != nil {
		t.Fatal(err)
	}
	n := tree.Root.Children
	if tree.Files != 3 || n[0].Children[0].Name != ".zfs" || n[1].Name != "a" || n[1].Apparent != 41 || n[2].Allocated != 2048 {
		t.Fatal("lost framing after vanished file")
	}
}
