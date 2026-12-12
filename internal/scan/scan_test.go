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
