// Package vault records the state of a folder before and after commands, and
// puts it back on request.
package vault

import (
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Vault holds the history of one protected folder.
type Vault struct {
	Root   string
	Limits Limits
	base   string // where every vault lives
	home   string // where this one lives

	packMu sync.Mutex
	where  map[string]location // packed objects, loaded on demand
}

// Op kinds.
const (
	KindRun  = "run"
	KindUndo = "undo"
	KindRedo = "redo"
)

// Op is one recorded command.
type Op struct {
	ID      int
	Kind    string
	Cmd     string
	Started time.Time
	Ended   time.Time
	Before  string // tree before the command
	After   string // tree after it; empty while running or if interrupted
	Changes int
	Of      int  // the op an undo or redo refers to
	Undone  bool // whether its effect is currently reverted
}

// Finished reports whether the state after the command was recorded.
func (o Op) Finished() bool { return o.After != "" }

// Base returns the folder that holds all vaults.
func Base() (string, error) {
	if d := os.Getenv("UNOOPS_HOME"); d != "" {
		return filepath.Abs(d)
	}
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "unoops"), nil
		}
	}
	if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "unoops"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".local", "share", "unoops"), nil
}

// ErrUnprotected means the folder is one unoops refuses to watch.
var ErrUnprotected = errors.New("this folder is not protected")

func canonical(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

func tooBroad(p string) bool {
	if filepath.Dir(p) == p {
		return true
	}
	if h, err := os.UserHomeDir(); err == nil && within(canonical(h), p) {
		return true // the home folder or anything above it
	}
	if w := os.Getenv("SystemRoot"); w != "" && within(p, canonical(w)) {
		return true
	}
	return false
}

// FindRoot picks the folder to protect: the enclosing Git repository, or the
// current folder when there is none.
func FindRoot(cwd string) (string, error) {
	cwd = canonical(cwd)
	for d := cwd; !tooBroad(d); d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, nil
		}
	}
	if tooBroad(cwd) {
		return "", fmt.Errorf("%w: %s is too broad to snapshot", ErrUnprotected, cwd)
	}
	return cwd, nil
}

func key(root string) string {
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
	}
	s := sha256.Sum256([]byte(root))
	return hex.EncodeToString(s[:8])
}

func envInt(name string, def int64) int64 {
	if n, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil && n > 0 {
		return n
	}
	return def
}

func build(base, root, k string) *Vault {
	return &Vault{
		Root: root, base: base, home: filepath.Join(base, "vaults", k),
		Limits: Limits{
			MaxFile:  envInt("UNOOPS_MAX_FILE_MB", 100) << 20,
			MaxFiles: int(envInt("UNOOPS_MAX_FILES", 50000)),
			MaxCopy:  envInt("UNOOPS_MAX_TOTAL_MB", 2048) << 20,
		},
	}
}

// Open prepares the vault for root, creating it if needed.
func Open(root string) (*Vault, error) {
	base, err := Base()
	if err != nil {
		return nil, err
	}
	root = canonical(root)
	base = canonical(base)
	if within(root, base) {
		return nil, fmt.Errorf("%w: it holds unoops' own data", ErrUnprotected)
	}
	v := build(base, root, key(root))
	for _, d := range []string{"objects", "tmp", "trees", "ops"} {
		if err := os.MkdirAll(filepath.Join(v.home, d), 0o700); err != nil {
			return nil, err
		}
	}
	// The path may contain private names, so it lives beside the data it describes.
	p := filepath.Join(v.home, "root")
	if _, err := os.Stat(p); err != nil {
		if err := writeAtomic(p, []byte(root)); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// OpenKey reopens an existing vault by the key returned from Key.
func OpenKey(k string) (*Vault, error) {
	if b, err := hex.DecodeString(k); err != nil || len(b) != 8 {
		return nil, errors.New("bad vault key")
	}
	base, err := Base()
	if err != nil {
		return nil, err
	}
	base = canonical(base)
	b, err := os.ReadFile(filepath.Join(base, "vaults", k, "root"))
	if err != nil {
		return nil, err
	}
	return build(base, string(b), k), nil
}

// Key identifies the vault in shell hooks.
func (v *Vault) Key() string { return filepath.Base(v.home) }

// Nearby returns the existing vaults that cover cwd, nearest first.
func Nearby(cwd string) []*Vault {
	var out []*Vault
	for d := canonical(cwd); ; d = filepath.Dir(d) {
		if v, err := OpenKey(key(d)); err == nil {
			out = append(out, v)
		}
		if filepath.Dir(d) == d {
			return out
		}
	}
}

func (v *Vault) object(h string) string { return filepath.Join(v.home, "objects", h[:2], h[2:]) }

func (v *Vault) lock() (func(), error) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		f, err := tryLock(filepath.Join(v.home, "lock"))
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, errBusy) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another unoops is still working on this folder")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func writeAtomic(p string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// ---- trees and index ----

type savedIndex struct {
	Index index
	Name  string // tree name of Index.Tree, when it was saved as one
}

func (v *Vault) loadIndex() savedIndex {
	var s savedIndex
	f, err := os.Open(filepath.Join(v.home, "index"))
	if err != nil {
		return savedIndex{}
	}
	defer f.Close()
	if gob.NewDecoder(f).Decode(&s) != nil {
		return savedIndex{} // a damaged index only costs a slower scan
	}
	return s
}

func saveGob(p string, x any) error {
	var b strings.Builder
	if err := gob.NewEncoder(&b).Encode(x); err != nil {
		return err
	}
	return writeAtomic(p, []byte(b.String()))
}

func (v *Vault) saveTree(t Tree) (string, error) {
	paths := make([]string, 0, len(t))
	for p := range t {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		e := t[p]
		fmt.Fprintf(h, "%q %d %o %s %q %d\n", p, e.Kind, e.Mode, e.Hash, e.Target, e.MTime)
	}
	name := hex.EncodeToString(h.Sum(nil))
	p := filepath.Join(v.home, "trees", name)
	if _, err := os.Stat(p); err == nil {
		return name, nil
	}
	return name, saveGob(p, t)
}

func (v *Vault) loadTree(name string) (Tree, error) {
	f, err := os.Open(filepath.Join(v.home, "trees", name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var t Tree
	if err := gob.NewDecoder(f).Decode(&t); err != nil {
		return nil, fmt.Errorf("damaged snapshot: %w", err)
	}
	if t == nil {
		t = Tree{}
	}
	return t, nil
}

// snapshot scans the folder and returns its tree and the tree's name.
func (v *Vault) snapshot(ctx context.Context) (Tree, string, error) {
	old := v.loadIndex()
	ix, err := v.scan(ctx, old.Index)
	if err != nil {
		if _, serr := os.Stat(v.Root); errors.Is(serr, fs.ErrNotExist) {
			ix, err = index{Started: time.Now().UnixNano(), Tree: Tree{}}, nil
		}
	}
	if err != nil {
		// Keep what was already copied, so the next attempt gets further.
		if errors.Is(err, context.DeadlineExceeded) && len(ix.Tree) > len(old.Index.Tree) {
			_ = saveGob(filepath.Join(v.home, "index"), savedIndex{Index: ix})
		}
		return nil, "", err
	}
	if old.Name != "" && sameStat(old.Index.Tree, ix.Tree) {
		if _, err := os.Stat(filepath.Join(v.home, "trees", old.Name)); err == nil {
			if recent(ix) || recent(old.Index) {
				_ = saveGob(filepath.Join(v.home, "index"), savedIndex{ix, old.Name})
			}
			return ix.Tree, old.Name, nil
		}
	}
	name, err := v.saveTree(ix.Tree)
	if err != nil {
		return nil, "", err
	}
	return ix.Tree, name, saveGob(filepath.Join(v.home, "index"), savedIndex{ix, name})
}

// recent reports whether some cached hash is still inside the racy window.
func recent(ix index) bool {
	for _, e := range ix.Tree {
		if e.Kind == File && e.MTime >= ix.Started-racyWindow {
			return true
		}
	}
	return false
}

func sameStat(a, b Tree) bool {
	if len(a) != len(b) {
		return false
	}
	for p, x := range a {
		if y, ok := b[p]; !ok || x != y {
			return false
		}
	}
	return true
}

// ---- ops ----

func (v *Vault) opPath(id int) string {
	return filepath.Join(v.home, "ops", strconv.Itoa(id)+".json")
}

func (v *Vault) saveOp(o Op) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return writeAtomic(v.opPath(o.ID), b)
}

// Op loads one recorded command.
func (v *Vault) Op(id int) (Op, error) {
	var o Op
	b, err := os.ReadFile(v.opPath(id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return o, fmt.Errorf("there is no command #%d in this folder's history", id)
		}
		return o, err
	}
	return o, json.Unmarshal(b, &o)
}

// Ops lists the recorded commands, newest first.
func (v *Vault) Ops() ([]Op, error) {
	des, err := os.ReadDir(filepath.Join(v.home, "ops"))
	if err != nil {
		return nil, err
	}
	var out []Op
	for _, d := range des {
		id, err := strconv.Atoi(strings.TrimSuffix(d.Name(), ".json"))
		if err != nil {
			continue
		}
		if o, err := v.Op(id); err == nil {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (v *Vault) nextID() int {
	p := filepath.Join(v.home, "last")
	n := 0
	if b, err := os.ReadFile(p); err == nil {
		n, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if ops, err := v.Ops(); err == nil && len(ops) > 0 {
		n = max(n, ops[0].ID)
	}
	n++
	_ = writeAtomic(p, []byte(strconv.Itoa(n)))
	return n
}

// Begin records the folder right before a command runs.
func (v *Vault) Begin(ctx context.Context, cmd string) (Op, error) {
	unlock, err := v.lock()
	if err != nil {
		return Op{}, err
	}
	defer unlock()
	_, name, err := v.snapshot(ctx)
	if err != nil {
		return Op{}, err
	}
	o := Op{ID: v.nextID(), Kind: KindRun, Cmd: cmd, Started: time.Now(), Before: name}
	return o, v.saveOp(o)
}

// End records the folder right after the command. Commands that changed
// nothing are dropped from the history.
func (v *Vault) End(ctx context.Context, id int) (Op, error) {
	unlock, err := v.lock()
	if err != nil {
		return Op{}, err
	}
	defer unlock()
	o, err := v.Op(id)
	if err != nil || o.Finished() {
		return o, err
	}
	before, err := v.loadTree(o.Before)
	if err != nil {
		return o, err
	}
	after, name, err := v.snapshot(ctx)
	if err != nil {
		return o, err
	}
	o.Changes = len(Diff(before, after))
	if o.Changes == 0 {
		return o, os.Remove(v.opPath(id))
	}
	o.After, o.Ended = name, time.Now()
	// When unoops itself was called through an alias or a script, the command
	// and the restore are the same change: only the restore belongs in the log.
	if ops, err := v.Ops(); err == nil {
		for _, u := range ops {
			if u.ID > id && u.Kind != KindRun && u.Before == o.Before && u.After == o.After {
				o.Changes = 0
				return o, os.Remove(v.opPath(id))
			}
		}
	}
	if err := v.saveOp(o); err != nil {
		return o, err
	}
	if id%25 == 0 {
		_ = v.gc()
	}
	return o, nil
}

// ---- cleanup ----

const (
	keepOps = 200
	keepFor = 30 * 24 * time.Hour
)

// GC forgets old history and deletes contents nothing refers to anymore.
func (v *Vault) GC() error {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return v.gc()
}

func (v *Vault) gc() error {
	ops, err := v.Ops()
	if err != nil {
		return err
	}
	trees := map[string]bool{}
	for i, o := range ops {
		if i >= keepOps || time.Since(o.Started) > keepFor {
			_ = os.Remove(v.opPath(o.ID))
			continue
		}
		trees[o.Before], trees[o.After] = true, true
	}
	ix := v.loadIndex()
	trees[ix.Name] = true
	if tmp, err := os.ReadDir(filepath.Join(v.home, "tmp")); err == nil {
		for _, d := range tmp { // leftovers of a process that was killed
			_ = os.Remove(filepath.Join(v.home, "tmp", d.Name()))
		}
	}
	objects := map[string]bool{}
	mark := func(t Tree) {
		for _, e := range t {
			if e.Hash != "" {
				objects[e.Hash] = true
			}
		}
	}
	mark(ix.Index.Tree)
	des, err := os.ReadDir(filepath.Join(v.home, "trees"))
	if err != nil {
		return err
	}
	for _, d := range des {
		if !trees[d.Name()] {
			_ = os.Remove(filepath.Join(v.home, "trees", d.Name()))
			continue
		}
		t, err := v.loadTree(d.Name())
		if err != nil {
			return err // never delete contents while a snapshot is unreadable
		}
		mark(t)
	}
	if err := v.gcPacks(objects); err != nil {
		return err
	}
	return filepath.WalkDir(filepath.Join(v.home, "objects"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !objects[filepath.Base(filepath.Dir(p))+d.Name()] {
			_ = os.Remove(p)
		}
		return nil
	})
}

// Usage returns the disk space taken by this vault.
func (v *Vault) Usage() int64 {
	var n int64
	_ = filepath.WalkDir(v.home, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Forget deletes the whole history of this folder.
func (v *Vault) Forget() error {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	unlock()
	return os.RemoveAll(v.home)
}

// ---- pause marker, for folders over the limits ----

// Paused reports whether a recent attempt found the folder over the limits.
func (v *Vault) Paused() bool {
	fi, err := os.Stat(filepath.Join(v.home, "paused"))
	return err == nil && time.Since(fi.ModTime()) < time.Hour
}

// SetPaused records or clears that state.
func (v *Vault) SetPaused(on bool) {
	p := filepath.Join(v.home, "paused")
	if on {
		_ = os.WriteFile(p, nil, 0o600)
	} else {
		_ = os.Remove(p)
	}
}
