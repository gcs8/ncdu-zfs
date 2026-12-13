package scan

import (
	"fmt"
	"testing"
	"time"
)

func TestObjectPopulation(t *testing.T) {
	root := &Node{Dir: true, Device: 42}
	folder := &Node{Dir: true, Name: "two words", Inode: 1, Device: 42, Changed: 17}
	root.Children = []*Node{folder}
	tree := &Tree{Plan: Plan{OS: "Linux", Mount: "/lab"}, Root: root, Completed: time.Now()}
	for i := 2; i < 1100; i++ {
		folder.Children = append(folder.Children, &Node{Name: fmt.Sprint(i), Regular: true, Device: 42, Inode: uint64(i), Size: 4096, Changed: 22})
	}
	folder.Children = append(folder.Children, &Node{Name: "other", Device: 99, Dir: true}, &Node{Name: "symlink", Device: 42}, &Node{Name: "hardlink", Device: 42, Inode: 99, Regular: true, Changed: 22})
	sel, n, err := tree.Objects(t.Context(), []*Node{root}, folder)
	if err != nil || n != 1099 || len(sel.Files) != 1024 || sel.Files[0].Path != "/lab/two words" {
		t.Fatal(n, len(sel.Files), err)
	}
	for i, r := range sel.Files {
		if i > 0 && r.Inode <= sel.Files[i-1].Inode {
			t.Fatal("duplicate or unstable IDs")
		}
	}
	tree.Incomplete = true
	if _, _, err = tree.Objects(t.Context(), []*Node{root}, folder); err == nil {
		t.Fatal("incomplete walk accepted")
	}
}
