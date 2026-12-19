package vault

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Verdict says what a restore would do with one path.
type Verdict int

const (
	Apply    Verdict = iota // put it back
	Done                    // already in the wanted state
	Conflict                // changed again since; left alone unless forced
	Lost                    // its content was never saved
)

// Step is one path of a restore.
type Step struct {
	Change
	Now     *Entry // current state
	Verdict Verdict
}

// Plan is a restore that has been worked out but not carried out.
type Plan struct {
	Op    Op
	Redo  bool
	Steps []Step
	tree  Tree // current state of the whole folder
}

// Count returns how many steps have the verdict.
func (p *Plan) Count(x Verdict) int {
	n := 0
	for _, s := range p.Steps {
		if s.Verdict == x {
			n++
		}
	}
	return n
}

// Undoable returns the newest finished command that has not been undone.
func (v *Vault) Undoable() (Op, bool) {
	ops, _ := v.Ops()
	for _, o := range ops {
		if o.Kind == KindRun && o.Finished() && !o.Undone {
			return o, true
		}
	}
	return Op{}, false
}

// Redoable returns the newest undo that still stands.
func (v *Vault) Redoable() (Op, bool) {
	ops, _ := v.Ops()
	for _, o := range ops {
		if o.Kind == KindUndo && !o.Undone {
			return o, true
		}
	}
	return Op{}, false
}

// Plan works out how to revert op. For an undo op, reverting it is a redo.
func (v *Vault) Plan(ctx context.Context, op Op) (*Plan, error) {
	unlock, err := v.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return v.plan(ctx, op)
}

func (v *Vault) plan(ctx context.Context, op Op) (*Plan, error) {
	before, err := v.loadTree(op.Before)
	if err != nil {
		return nil, err
	}
	now, _, err := v.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	after := now // an interrupted command is compared with the present
	if op.Finished() {
		if after, err = v.loadTree(op.After); err != nil {
			return nil, err
		}
	}
	p := &Plan{Op: op, Redo: op.Kind == KindUndo, tree: now}
	for _, c := range Diff(before, after) {
		s := Step{Change: c}
		if e, ok := now[c.Path]; ok {
			s.Now = &e
		}
		switch {
		case same(s.Now, c.Before):
			s.Verdict = Done
		case c.Before != nil && c.Before.Kind == Skipped,
			c.Before == nil && c.After.Kind == Skipped,
			s.Now != nil && s.Now.Kind == Skipped && s.Now.Why != "too large":
			s.Verdict = Lost
		case !same(s.Now, c.After):
			s.Verdict = Conflict
		}
		p.Steps = append(p.Steps, s)
	}
	return p, nil
}

func same(a, b *Entry) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Same(*b)
}

// Failure is a path that could not be restored.
type Failure struct {
	Path string
	Err  error
}

// Restore reverts op. The present state is saved first, so a restore can
// itself be reverted, even if it is interrupted half way.
func (v *Vault) Restore(ctx context.Context, op Op, force bool) (*Plan, []Failure, error) {
	unlock, err := v.lock()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	op, err = v.Op(op.ID)
	if err != nil {
		return nil, nil, err
	}
	if op.Undone {
		return nil, nil, fmt.Errorf("#%d has already been undone", op.ID)
	}
	p, err := v.plan(ctx, op)
	if err != nil {
		return nil, nil, err
	}
	var todo []Step
	for i := range p.Steps {
		s := &p.Steps[i]
		if s.Verdict == Conflict && force {
			s.Verdict = Apply
		}
		if s.Verdict != Apply {
			continue
		}
		// A file that outgrew the size limit has not been saved yet.
		if s.Now != nil && s.Now.Kind == Skipped {
			full := filepath.Join(v.Root, filepath.FromSlash(s.Path))
			h, _, err := v.saveFile(full, -1)
			if err != nil {
				return p, nil, fmt.Errorf("could not save the current %s: %w", s.Path, err)
			}
			e := *s.Now
			e.Kind, e.Hash, e.Why = File, h, ""
			p.tree[s.Path], s.Now = e, &e
		}
		todo = append(todo, *s)
	}
	if len(todo) == 0 {
		return p, nil, nil
	}

	name, err := v.saveTree(p.tree)
	if err != nil {
		return p, nil, err
	}
	me := Op{ID: v.nextID(), Kind: KindUndo, Cmd: op.Cmd, Started: time.Now(), Before: name, Of: op.ID}
	if p.Redo {
		me.Kind = KindRedo
	}
	if err := v.saveOp(me); err != nil {
		return p, nil, err
	}

	if err := os.MkdirAll(v.Root, 0o777); err != nil {
		return p, nil, err
	}
	root, err := os.OpenRoot(v.Root)
	if err != nil {
		return p, nil, err
	}
	fails := v.apply(root, todo)
	root.Close()

	// From here on nothing may be skipped because the caller gave up waiting.
	_, name, err = v.snapshot(context.WithoutCancel(ctx))
	if err != nil {
		return p, fails, err
	}
	me.After, me.Ended, me.Changes = name, time.Now(), len(todo)
	if err := v.saveOp(me); err != nil {
		return p, fails, err
	}
	if len(fails) > 0 {
		return p, fails, nil // the original stays available for another try
	}
	op.Undone = true
	if err := v.saveOp(op); err != nil {
		return p, nil, err
	}
	if p.Redo {
		if orig, err := v.Op(op.Of); err == nil {
			orig.Undone = false
			return p, nil, v.saveOp(orig)
		}
	}
	return p, nil, nil
}

// apply performs the steps inside root. os.Root guarantees that no path, not
// even through a symlink, can reach outside the folder.
func (v *Vault) apply(root *os.Root, steps []Step) []Failure {
	var fails []Failure
	bad := map[string]bool{}
	var mu sync.Mutex
	fail := func(p string, err error) {
		mu.Lock()
		defer mu.Unlock()
		if !bad[p] {
			bad[p] = true
			fails = append(fails, Failure{p, err})
		}
	}

	// Clear the way, deepest paths first.
	for i := len(steps) - 1; i >= 0; i-- {
		s := steps[i]
		if s.Now == nil || (s.Before != nil && s.Before.Kind == s.Now.Kind && s.Now.Kind != Link) {
			continue
		}
		if err := realParents(root, s.Path, false); err != nil {
			fail(s.Path, err)
			continue
		}
		if err := remove(root, s.Path); err != nil {
			if s.Now.Kind == Dir && s.Before == nil {
				// It holds something the command did not create: keep it.
				if f, oerr := root.Open(s.Path); oerr == nil {
					names, _ := f.Readdirnames(1)
					f.Close()
					if len(names) > 0 {
						continue
					}
				}
			}
			fail(s.Path, err)
		}
	}
	// Put folders and links back, parents first, then the files all at once.
	var files []Step
	for _, s := range steps {
		if s.Before == nil || bad[s.Path] {
			continue
		}
		if s.Before.Kind == File {
			files = append(files, s)
			continue
		}
		err := realParents(root, s.Path, true)
		if err == nil {
			switch s.Before.Kind {
			case Dir:
				if err = root.Mkdir(s.Path, 0o777); errors.Is(err, fs.ErrExist) {
					err = nil
				}
			case Link:
				err = root.Symlink(s.Before.Target, s.Path)
			}
		}
		if err != nil {
			fail(s.Path, err)
		}
	}
	var wg sync.WaitGroup
	ch := make(chan Step)
	for range min(8, max(2, runtime.NumCPU())) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for s := range ch {
				err := realParents(root, s.Path, true)
				if err == nil {
					err = v.writeFile(root, s.Path, *s.Before)
				}
				if err != nil {
					fail(s.Path, err)
				}
			}
		}()
	}
	for _, s := range files {
		ch <- s
	}
	close(ch)
	wg.Wait()
	// Folder permissions last, or a read-only folder would refuse its contents.
	if runtime.GOOS != "windows" {
		for i := len(steps) - 1; i >= 0; i-- {
			if s := steps[i]; s.Before != nil && s.Before.Kind == Dir && !bad[s.Path] {
				if err := root.Chmod(s.Path, fs.FileMode(s.Before.Mode)); err != nil {
					fail(s.Path, err)
				}
			}
		}
	}
	return fails
}

// realParents makes sure every parent is a true folder, not a link to another
// place, creating missing ones if asked.
func realParents(root *os.Root, p string, create bool) error {
	parts := strings.Split(path.Dir(p), "/")
	for i := range parts {
		d := path.Join(parts[:i+1]...)
		if d == "." {
			continue
		}
		fi, err := root.Lstat(d)
		if errors.Is(err, fs.ErrNotExist) && create {
			if err = root.Mkdir(d, 0o777); err == nil {
				continue
			}
			// Another worker may have just created it: look again.
			fi, err = root.Lstat(d)
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is no longer a folder", d)
		}
	}
	return nil
}

func remove(root *os.Root, p string) error {
	err := root.Remove(p)
	if err != nil && runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) {
		if fi, lerr := root.Lstat(p); lerr == nil && fi.Mode().IsRegular() {
			_ = root.Chmod(p, 0o666) // read-only files cannot be deleted on Windows
			err = root.Remove(p)
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// writeFile rebuilds a file beside its destination and swaps it in only after
// its content has been verified.
func (v *Vault) writeFile(root *os.Root, p string, e Entry) error {
	in, err := v.openObject(e.Hash)
	if err != nil {
		return fmt.Errorf("saved content is missing: %w", err)
	}
	defer in.Close()
	var r [6]byte
	_, _ = rand.Read(r[:])
	tmp := path.Join(path.Dir(p), ".unoops-"+hex.EncodeToString(r[:]))
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = root.Remove(tmp)
		}
	}()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), in)
	// No fsync: the content stays in the store, so after a power cut the same
	// undo can simply be run again.
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != e.Hash {
		return errors.New("saved content is damaged; the file was left as it is")
	}
	t := time.Unix(0, e.MTime)
	if err := root.Chtimes(tmp, t, t); err != nil {
		return err
	}
	mode := fs.FileMode(e.Mode)
	if runtime.GOOS == "windows" {
		mode |= 0o444
		if fi, err := root.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o200 == 0 {
			_ = root.Chmod(p, 0o666)
		}
	}
	if err := root.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := root.Rename(tmp, p); err != nil {
		return err
	}
	ok = true
	return nil
}
