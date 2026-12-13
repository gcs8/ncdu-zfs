package scan

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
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

func TestStatAncestry(t *testing.T) {
	dir := t.TempDir()
	mount := filepath.Join(dir, "tank")
	a := mount + "/a"
	target := a + "/file"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(a, 0700))
	must(os.WriteFile(target, []byte("file"), 0600))
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("MOUNT", mount)
	must(os.WriteFile(dir+"/zfs", []byte("#!/bin/sh\nprintf 'tank/fs\\t17\\tyes\\t%s\\n' \"$MOUNT\"\n"), 0700))
	node := func(p string) *Node {
		info, err := os.Lstat(p)
		must(err)
		st := info.Sys().(*syscall.Stat_t)
		args := []string{"-c", "%Z", p}
		if runtime.GOOS == "freebsd" {
			args = []string{"-f", "%c", p}
		}
		raw, err := exec.Command("stat", args...).Output()
		must(err)
		changed, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		must(err)
		return &Node{Name: filepath.Base(p), Dir: info.IsDir(), Regular: info.Mode().IsRegular(),
			Device: uint64(st.Dev), Inode: st.Ino, Size: uint64(info.Size()), Changed: changed}
	}
	root, parent, file := node(mount), node(a), node(target)
	root.Children = []*Node{parent}
	parent.Children = []*Node{file}
	system := "Linux"
	if runtime.GOOS == "freebsd" {
		system = "FreeBSD"
	}
	tree := Tree{Plan: Plan{OS: system, Mount: mount}, Completed: time.Now(), Root: root}
	check := func(label string, parents []*Node, n *Node, ok bool) {
		t.Helper()
		s, _, err := tree.Objects(t.Context(), parents, n)
		if err == nil {
			q := runner.Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-C"}
			_, err = q.ObjectRead(t.Context(), runner.Local{}, block.Target{Name: "tank/fs", Objset: 17}, s)
		}
		if (err == nil) != ok {
			t.Errorf("%s: accepted=%t, %v", label, err == nil, err)
		}
	}
	parents := []*Node{root, parent}
	check("unchanged", parents, file, true)
	parent.Inode++
	check("changed ancestor", parents, file, false)
	parent.Inode--
	root.Inode++
	check("replaced mount", parents, file, false)
	root.Inode--
	// Make the mount report a different device, even though every
	// descendant's stat is unchanged. Do not touch any child on failure.
	statBin, err := exec.LookPath("stat")
	must(err)
	t.Setenv("REAL_STAT", statBin)
	t.Setenv("MARK", dir+"/child")
	t.Setenv("ROOT_INODE", fmt.Sprint(root.Inode))
	if runtime.GOOS == "linux" {
		must(os.WriteFile(dir+"/stat", []byte(`#!/bin/sh
 if [ "$4" = "$MOUNT" ]; then echo "0 $ROOT_INODE 41c0 4096 1"; exit; fi
 touch "$MARK"; exec "$REAL_STAT" "$@"`), 0700))
		check("foreign mount device", parents, file, false)
		if _, err := os.Stat(dir + "/child"); !os.IsNotExist(err) {
			t.Error("descendant probed before anchor")
		}
		must(os.Remove(dir + "/stat"))
	}
	must(os.Rename(a, mount+"/other"))
	must(os.Symlink(mount+"/other", a))
	check("intermediate link to same inode", parents, file, false)
	must(os.Remove(a))
	must(os.Mkdir(a, 0700))
	must(os.Link(mount+"/other/file", target))
	file = node(target)
	parent.Children = []*Node{file}
	check("same-device hard link", parents, file, false)
	for _, d := range []string{mount, a} {
		must(os.Mkdir(d+"/.zfs", 0700))
		n := node(d + "/.zfs")
		p := parents
		if d == mount {
			p = p[:1]
		}
		p[len(p)-1].Children = []*Node{n}
		check(".zfs suffix", p, n, false)
	}
}
