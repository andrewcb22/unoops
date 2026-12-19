package vault

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var bg = context.Background()

func setup(t *testing.T) *Vault {
	t.Helper()
	t.Setenv("UNOOPS_HOME", filepath.Join(t.TempDir(), "data"))
	root := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	v, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func put(t *testing.T, v *Vault, p, s string) {
	t.Helper()
	full := filepath.Join(v.Root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, v *Vault, p, s string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(v.Root, p))
	if err != nil || string(b) != s {
		t.Fatalf("%s = %q, %v; want %q", p, b, err, s)
	}
}

func gone(t *testing.T, v *Vault, p string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(v.Root, p)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s should not exist (%v)", p, err)
	}
}

func del(t *testing.T, v *Vault, p string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(v.Root, p)); err != nil {
		t.Fatal(err)
	}
}

func during(t *testing.T, v *Vault, f func()) Op {
	t.Helper()
	o, err := v.Begin(bg, "test")
	if err != nil {
		t.Fatal(err)
	}
	f()
	o, err = v.End(bg, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func restore(t *testing.T, v *Vault, o Op, force bool) *Plan {
	t.Helper()
	p, fails, err := v.Restore(bg, o, force)
	if err != nil || len(fails) > 0 {
		t.Fatal(err, fails)
	}
	return p
}

func tree(t *testing.T, v *Vault) Tree {
	t.Helper()
	x, _, err := v.snapshot(bg)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// link creates a symlink, or skips the test where Windows forbids them.
func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("links need a privilege on Windows:", err)
		}
		t.Fatal(err)
	}
}

func TestDeleteTreeAndRedo(t *testing.T) {
	v := setup(t)
	put(t, v, "photos/2024/a.jpg", "aaa")
	put(t, v, "photos/b.jpg", "")
	put(t, v, "photos/ção é.txt", "utf")
	if err := os.Mkdir(filepath.Join(v.Root, "photos", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := tree(t, v)
	o := during(t, v, func() { del(t, v, "photos") })
	restore(t, v, o, false)
	if d := Diff(before, tree(t, v)); len(d) != 0 {
		t.Fatalf("not identical after undo: %+v", d)
	}
	r, ok := v.Redoable()
	if !ok {
		t.Fatal("no redo")
	}
	restore(t, v, r, false)
	gone(t, v, "photos")
	o, ok = v.Undoable()
	if !ok {
		t.Fatal("redo should make the command undoable again")
	}
	restore(t, v, o, false)
	want(t, v, "photos/2024/a.jpg", "aaa")
}

func TestOverwriteRenameCreate(t *testing.T) {
	v := setup(t)
	put(t, v, "a.txt", "one")
	put(t, v, "old.txt", "move me")
	o := during(t, v, func() {
		put(t, v, "a.txt", "two") // same size, immediately after the snapshot
		if err := os.Rename(filepath.Join(v.Root, "old.txt"), filepath.Join(v.Root, "new.txt")); err != nil {
			t.Fatal(err)
		}
		put(t, v, "made/x/y.txt", "new")
	})
	restore(t, v, o, false)
	want(t, v, "a.txt", "one")
	want(t, v, "old.txt", "move me")
	gone(t, v, "new.txt")
	gone(t, v, "made")
}

func TestLaterEditsSurvive(t *testing.T) {
	v := setup(t)
	put(t, v, "a", "1")
	put(t, v, "b", "1")
	o := during(t, v, func() { put(t, v, "a", "2"); put(t, v, "b", "2"); put(t, v, "dir/made", "x") })
	put(t, v, "a", "my own work")
	put(t, v, "dir/mine", "my own file")
	p := restore(t, v, o, false)
	want(t, v, "a", "my own work")
	want(t, v, "b", "1")
	want(t, v, "dir/mine", "my own file")
	gone(t, v, "dir/made")
	if p.Count(Conflict) != 1 {
		t.Fatalf("conflicts: %+v", p.Steps)
	}
}

func TestUndoCalledThroughAnAlias(t *testing.T) {
	v := setup(t)
	put(t, v, "a", "1")
	o := during(t, v, func() { del(t, v, "a") })
	wrapper := during(t, v, func() { restore(t, v, o, false) })
	if _, err := v.Op(wrapper.ID); err == nil {
		t.Fatal("the restore was recorded twice")
	}
	if u, ok := v.Undoable(); ok {
		t.Fatalf("nothing should be left to undo, got %+v", u)
	}
}

func TestForceIsReversible(t *testing.T) {
	v := setup(t)
	put(t, v, "a", "1")
	o := during(t, v, func() { put(t, v, "a", "2") })
	put(t, v, "a", "3")
	restore(t, v, o, true)
	want(t, v, "a", "1")
	r, _ := v.Redoable()
	restore(t, v, r, false)
	want(t, v, "a", "3")
}

func TestFileAndFolderSwap(t *testing.T) {
	v := setup(t)
	put(t, v, "x", "file")
	put(t, v, "d/in", "inside")
	o := during(t, v, func() {
		del(t, v, "x")
		put(t, v, "x/now/dir", "1")
		del(t, v, "d")
		put(t, v, "d", "now a file")
	})
	restore(t, v, o, false)
	want(t, v, "x", "file")
	want(t, v, "d/in", "inside")
}

func TestWholeFolderDeleted(t *testing.T) {
	v := setup(t)
	put(t, v, "a/b", "1")
	o := during(t, v, func() {
		if err := os.RemoveAll(v.Root); err != nil {
			t.Fatal(err)
		}
	})
	restore(t, v, o, false)
	want(t, v, "a/b", "1")
}

func TestLargeFilesAreNeverMistaken(t *testing.T) {
	v := setup(t)
	v.Limits.MaxFile = 10
	put(t, v, "big", strings.Repeat("x", 50))
	put(t, v, "grows", "small")
	o := during(t, v, func() {
		del(t, v, "big")
		put(t, v, "grows", strings.Repeat("y", 60))
		put(t, v, "huge", strings.Repeat("z", 70))
	})
	p := restore(t, v, o, false)
	want(t, v, "grows", "small")
	want(t, v, "huge", strings.Repeat("z", 70)) // never saved, so never removed
	if p.Count(Lost) != 2 {
		t.Fatalf("lost: %+v", p.Steps)
	}
	r, _ := v.Redoable()
	restore(t, v, r, false)
	want(t, v, "grows", strings.Repeat("y", 60))
}

func TestIgnoredFilesAndEmptyHistory(t *testing.T) {
	v := setup(t)
	put(t, v, "node_modules/m/i.js", "1")
	put(t, v, IgnoreFile, "# comment\n*.log\nout/cache\n")
	o := during(t, v, func() {
		put(t, v, "node_modules/m/i.js", "2")
		put(t, v, "x.log", "1")
		put(t, v, "out/cache/z", "1")
	})
	if o.Changes != 1 { // only the folder "out"
		t.Fatalf("%d changes", o.Changes)
	}
	o = during(t, v, func() { put(t, v, "x.log", "2") })
	if _, err := v.Op(o.ID); err == nil {
		t.Fatal("a command without changes should leave no trace")
	}
}

func TestInterruptedCommand(t *testing.T) {
	v := setup(t)
	put(t, v, "a", "1")
	o, err := v.Begin(bg, "killed")
	if err != nil {
		t.Fatal(err)
	}
	put(t, v, "a", "2")
	if _, ok := v.Undoable(); ok {
		t.Fatal("an unfinished command must not be picked by default")
	}
	restore(t, v, o, false)
	want(t, v, "a", "1")
}

// A restore that stops half way must be repeatable, and must never put
// damaged content in the folder.
func TestFailureHalfWay(t *testing.T) {
	v := setup(t)
	put(t, v, "a", "aaa")
	put(t, v, "b", "bbb")
	o := during(t, v, func() { del(t, v, "a"); del(t, v, "b") })
	before, err := v.loadTree(o.Before)
	if err != nil {
		t.Fatal(err)
	}
	obj := v.object(before["b"].Hash)
	if err := os.WriteFile(obj, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, fails, err := v.Restore(bg, o, false)
	if err != nil || len(fails) != 1 || fails[0].Path != "b" {
		t.Fatal(err, fails)
	}
	want(t, v, "a", "aaa")
	gone(t, v, "b")
	if err := os.WriteFile(obj, []byte("bbb"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, ok := v.Undoable()
	if !ok {
		t.Fatal("a partial undo must stay available")
	}
	restore(t, v, o, false)
	want(t, v, "b", "bbb")
	names, _ := filepath.Glob(filepath.Join(v.Root, ".unoops-*"))
	if len(names) > 0 {
		t.Fatal("temporary files left behind", names)
	}
}

func TestGCKeepsWhatIsNeeded(t *testing.T) {
	v := setup(t)
	put(t, v, "a", "keep me")
	put(t, v, "b", "old content")
	old := during(t, v, func() { put(t, v, "b", "x") })
	o := during(t, v, func() { del(t, v, "a") })
	old.Started = time.Now().Add(-2 * keepFor)
	if err := v.saveOp(old); err != nil {
		t.Fatal(err)
	}
	if err := v.GC(); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Op(old.ID); err == nil {
		t.Fatal("old command survived")
	}
	count := 0
	_ = filepath.WalkDir(filepath.Join(v.home, "objects"), func(_ string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if count != 2 {
		t.Fatalf("%d objects, want 2", count)
	}
	restore(t, v, o, false)
	want(t, v, "a", "keep me")
}

func TestLimits(t *testing.T) {
	v := setup(t)
	for i := range 5 {
		put(t, v, fmt.Sprint("f", i), strings.Repeat("x", 100)+fmt.Sprint(i))
	}
	v.Limits.MaxFiles = 3
	if _, err := v.Begin(bg, "x"); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	v.Limits.MaxFiles, v.Limits.MaxCopy = 100, 200
	if _, err := v.Begin(bg, "x"); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

func TestRoots(t *testing.T) {
	h := canonical(t.TempDir())
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	for _, p := range []string{h, filepath.Dir(h), filepath.VolumeName(h) + string(filepath.Separator)} {
		if r, err := FindRoot(p); !errors.Is(err, ErrUnprotected) {
			t.Errorf("%s should be refused, got %s", p, r)
		}
	}
	sub := filepath.Join(h, "repo", "src")
	if err := os.MkdirAll(filepath.Join(h, "repo", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if r, err := FindRoot(sub); err != nil || r != filepath.Join(h, "repo") {
		t.Error(r, err)
	}
}

func TestReadOnlyFile(t *testing.T) {
	v := setup(t)
	put(t, v, "ro", "1")
	p := filepath.Join(v.Root, "ro")
	if err := os.Chmod(p, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
	o := during(t, v, func() {
		_ = os.Chmod(p, 0o644)
		put(t, v, "ro", "2")
		_ = os.Chmod(p, 0o444)
	})
	restore(t, v, o, false)
	want(t, v, "ro", "1")
	if fi, err := os.Stat(p); err != nil || fi.Mode()&0o200 != 0 {
		t.Error("read-only flag lost", err)
	}
}

func TestLinks(t *testing.T) {
	v := setup(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "f"), []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(v.Root, "link")
	link(t, outside, at)
	put(t, v, "d/f", "inside")
	o := during(t, v, func() {
		_ = os.Remove(at)
		del(t, v, "d")
		link(t, outside, filepath.Join(v.Root, "d")) // the folder becomes a way out
	})
	restore(t, v, o, false)
	if got, _ := os.Readlink(at); got != outside {
		t.Errorf("link = %q", got)
	}
	want(t, v, "d/f", "inside")
	if b, _ := os.ReadFile(filepath.Join(outside, "f")); string(b) != "safe" {
		t.Fatal("wrote outside the folder")
	}
}

func TestEscapeThroughLaterLink(t *testing.T) {
	v := setup(t)
	outside := t.TempDir()
	put(t, v, "d/f", "inside")
	o := during(t, v, func() { del(t, v, "d/f") })
	del(t, v, "d")
	link(t, outside, filepath.Join(v.Root, "d"))
	_, fails, err := v.Restore(bg, o, false)
	if err != nil || len(fails) != 1 {
		t.Fatal(err, fails)
	}
	if des, _ := os.ReadDir(outside); len(des) != 0 {
		t.Fatal("wrote outside the folder")
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	v := setup(t)
	put(t, v, "run.sh", "#!/bin/sh")
	put(t, v, "locked/f", "1")
	locked := filepath.Join(v.Root, "locked")
	_ = os.Chmod(filepath.Join(v.Root, "run.sh"), 0o750)
	_ = os.Chmod(locked, 0o555)
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	o := during(t, v, func() {
		_ = os.Chmod(locked, 0o755)
		del(t, v, "locked")
		_ = os.Chmod(filepath.Join(v.Root, "run.sh"), 0o600)
	})
	restore(t, v, o, false)
	for p, m := range map[string]os.FileMode{"run.sh": 0o750, "locked": 0o555} {
		fi, err := os.Stat(filepath.Join(v.Root, p))
		if err != nil || fi.Mode().Perm() != m {
			t.Errorf("%s: %v %v", p, fi, err)
		}
	}
}

func TestPacks(t *testing.T) {
	v := setup(t)
	name := func(i int) string { return fmt.Sprintf("d%d/f%d", i%7, i) }
	const n = packFrom * 4
	for i := range n {
		put(t, v, name(i), strings.Repeat(fmt.Sprint("content ", i), 1+i%5))
	}
	put(t, v, "large", strings.Repeat("L", packItem+10))
	before := tree(t, v)
	if m, err := v.located(); err != nil || len(m) != n {
		t.Fatal(len(m), err)
	}
	o := during(t, v, func() {
		for i := range n - 10 {
			del(t, v, name(i))
		}
		del(t, v, "large")
	})
	// Survives cleanup while the history needs it, from a fresh process too.
	if err := v.GC(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenKey(v.Key())
	if err != nil {
		t.Fatal(err)
	}
	restore(t, again, o, false)
	if d := Diff(before, tree(t, again)); len(d) != 0 {
		t.Fatalf("%d differences after undo", len(d))
	}

	// Once forgotten, the pack shrinks to what the folder still holds.
	for i := range n - 10 {
		del(t, v, name(i))
	}
	v = again
	tree(t, v)
	ops, _ := v.Ops()
	for _, x := range ops {
		x.Started = time.Now().Add(-2 * keepFor)
		if err := v.saveOp(x); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.GC(); err != nil {
		t.Fatal(err)
	}
	if m, err := v.located(); err != nil || len(m) != 10 {
		t.Fatal(len(m), err)
	}
	o = during(t, v, func() { del(t, v, name(n-1)) })
	restore(t, v, o, false)
	want(t, v, name(n-1), strings.Repeat(fmt.Sprint("content ", n-1), 1+(n-1)%5))
}

func TestTimeoutMakesProgress(t *testing.T) {
	v := setup(t)
	for i := range 200 {
		put(t, v, fmt.Sprint("f", i), fmt.Sprint("content ", i))
	}
	ctx, cancel := context.WithDeadline(bg, time.Now().Add(-time.Second))
	defer cancel()
	if _, err := v.Begin(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	o := during(t, v, func() { del(t, v, "f7") })
	restore(t, v, o, false)
	want(t, v, "f7", "content 7")
}
