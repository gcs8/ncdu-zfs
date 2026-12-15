package main

import (
	"errors"
	"flag"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func doc(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../..", path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Use the CLI parser, including flags registered only after the subcommand.
func cliHelp(t *testing.T, args ...string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "help")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old }()
	if err := run(t.Context(), append(args, "--help"), io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("%v --help: %v", args, err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReferenceHelp(t *testing.T) {
	ref := doc(t, "docs/REFERENCE.md")
	help := cliHelp(t)
	usageLine := regexp.MustCompile(`(?m)^[ \t]*ncdu-zfs \[flags\] ([\w-]+).*`)
	commands := usageLine.FindAllStringSubmatch(help, -1)
	if len(commands) == 0 {
		t.Fatal("no subcommands found in --help")
	}
	known := map[string]bool{}
	for _, command := range commands {
		known[command[1]] = true
		usage := strings.TrimSpace(command[0])
		if !strings.Contains(ref, "\n"+usage+"\n") {
			t.Errorf("REFERENCE.md missing usage: %s", usage)
		}
		help += cliHelp(t, command[1])
	}
	for _, command := range usageLine.FindAllStringSubmatch(ref, -1) {
		if !known[command[1]] {
			t.Errorf("REFERENCE.md unknown subcommand: %s", command[1])
		}
	}
	// PrintDefaults spells flags with one dash. Match whole names in the flag table,
	// not substrings like --timeout in --zdb-timeout or incidental prose.
	flags := regexp.MustCompile(`(?m)^  -([\w-]+)\b`).FindAllStringSubmatch(help, -1)
	if len(flags) == 0 {
		t.Fatal("no flags found in --help")
	}
	table := map[string]bool{"help": false}
	for _, f := range flags {
		table[f[1]] = false
	}
	flagName := regexp.MustCompile(`--([\w-]+)`)
	for line := range strings.Lines(ref) {
		if strings.HasPrefix(line, "| `--") {
			for _, name := range flagName.FindAllStringSubmatch(strings.SplitN(line, "|", 3)[1], -1) {
				if _, ok := table[name[1]]; !ok {
					t.Errorf("REFERENCE.md unknown flag: --%s", name[1])
				}
				table[name[1]] = true
			}
		}
	}
	for name, found := range table {
		if !found {
			t.Errorf("REFERENCE.md missing flag: --%s", name)
		}
	}
}

func TestDocLinks(t *testing.T) {
	// Inline Markdown, reference definitions and HTML images. Resolve paths
	// relative to the source file, including links between sibling guides.
	links := regexp.MustCompile(`(?im)(?:\]\(|^\[[^\]]+\]:\s*|<img\s+[^>]*?src=["'])([^\s)"']+)`)
	headings := regexp.MustCompile(`(?m)^#{1,6} +(.+)$`)
	punctuation := regexp.MustCompile(`[^\pL\pN_ -]`)
	anchors := map[string]map[string]bool{}
	images := map[string]bool{}
	check := func(file string) {
		for _, match := range links.FindAllStringSubmatch(doc(t, file), -1) {
			href := match[1]
			u, err := url.Parse(href)
			if err != nil {
				t.Errorf("%s: invalid link %s", file, href)
				continue
			}
			if u.IsAbs() || u.Host != "" {
				continue
			}
			path, anchor := u.Path, u.Fragment
			if path == "" {
				path = file
			} else {
				path = filepath.Join(filepath.Dir(file), path)
			}
			if !filepath.IsLocal(path) {
				t.Errorf("%s: nonlocal path %s", file, href)
				continue
			}
			info, err := os.Stat(filepath.Join("../..", path))
			if err != nil {
				t.Errorf("%s: missing target %s", file, href)
				continue
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".png", ".gif", ".svg", ".jpg", ".jpeg", ".webp":
				if !info.Mode().IsRegular() {
					t.Errorf("%s: missing image %s", file, href)
				}
				images[path] = true
			case ".md":
				if anchor == "" {
					continue
				}
				if anchors[path] == nil {
					anchors[path] = map[string]bool{}
					for _, h := range headings.FindAllStringSubmatch(doc(t, path), -1) {
						slug := punctuation.ReplaceAllString(strings.ToLower(strings.TrimSpace(h[1])), "")
						anchors[path][strings.ReplaceAll(slug, " ", "-")] = true
					}
				}
				if !anchors[path][anchor] {
					t.Errorf("%s: missing heading for %s", file, href)
				}
			}
		}
	}
	err := fs.WalkDir(os.DirFS("../.."), ".", func(path string, entry fs.DirEntry, err error) error {
		if path == ".git" && err == nil && entry.IsDir() {
			return fs.SkipDir
		}
		if err == nil && entry.Type().IsRegular() && strings.HasSuffix(path, ".md") {
			check(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range screenshotNames(t) {
		if !images[filepath.Join("docs/images", name)] {
			t.Errorf("unreferenced image: %s", name)
		}
	}
}

func screenshotNames(t *testing.T) []string {
	entries, err := os.ReadDir("../../docs/images")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestScreenshotOutputs(t *testing.T) {
	outputs := map[string]bool{}
	names := regexp.MustCompile(`["']([\w.-]+\.(?:png|gif))["']`)
	for _, m := range names.FindAllStringSubmatch(doc(t, "docs/screenshots.py"), -1) {
		outputs[m[1]] = true
	}
	for _, name := range screenshotNames(t) {
		if !outputs[name] {
			t.Errorf("screenshots.py does not generate %s", name)
		}
		delete(outputs, name)
	}
	for name := range outputs {
		t.Errorf("missing screenshots.py output: %s", name)
	}
}
