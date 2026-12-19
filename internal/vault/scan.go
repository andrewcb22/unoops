package vault

import (
	"context"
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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Kind is the type of a recorded path.
type Kind uint8

const (
	File Kind = iota + 1
	Dir
	Link
	// Skipped marks something that exists but whose content was not saved
	// (too large, unreadable, or a special file). It is recorded so that an
	// undo can never mistake it for a file the command created.
	Skipped
)

// Entry is the state of one path at one moment.
type Entry struct {
	Kind   Kind
	Mode   uint32
	Size   int64
	MTime  int64
	CTime  int64
	Hash   string // content hash for files
	Target string // destination for symlinks
	Why    string // reason, when Kind is Skipped
}

// Same reports whether two entries hold the same content. Timestamps are
// deliberately ignored: touching a file is not a change worth undoing.
func (e Entry) Same(o Entry) bool {
	if e.Kind != o.Kind {
		return false
	}
	switch e.Kind {
	case File:
		return e.Hash == o.Hash && e.Mode == o.Mode
	case Link:
		return e.Target == o.Target
	case Dir:
		return e.Mode == o.Mode
	}
	return e.Size == o.Size && e.MTime == o.MTime
}

// Tree maps slash-separated paths, relative to the root, to their state.
type Tree map[string]Entry

// index is a tree plus the time its scan began. A file whose timestamp is too
// close to that moment may have changed again without its timestamp moving, so
// its cached hash is not trusted.
type index struct {
	Started int64
	Tree    Tree
}

const racyWindow = int64(2 * time.Second)

// Limits keep a snapshot from becoming slower than the mistake it guards against.
type Limits struct {
	MaxFile  int64
	MaxFiles int
	MaxCopy  int64
}

// ErrLimit means the folder is too big to protect with the current limits.
var ErrLimit = errors.New("folder exceeds the protection limits")

var alwaysIgnored = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true,
	".venv": true, "venv": true, "__pycache__": true,
}

// IgnoreFile lists extra names or patterns to leave out, one per line.
const IgnoreFile = ".unoopsignore"

func loadIgnore(root string) []string {
	b, err := os.ReadFile(filepath.Join(root, IgnoreFile))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.Trim(strings.TrimSpace(l), "/")
		if l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

func ignored(rel, name string, extra []string) bool {
	if alwaysIgnored[name] {
		return true
	}
	for _, p := range extra {
		target := name
		if strings.Contains(p, "/") {
			target = rel
		}
		if ok, _ := path.Match(p, target); ok {
			return true
		}
	}
	return false
}

func modeOf(fi fs.FileInfo) uint32 {
	if runtime.GOOS == "windows" {
		// Only the read-only bit is real on Windows.
		return uint32(fi.Mode().Perm() & 0o200)
	}
	return uint32(fi.Mode().Perm())
}

type job struct {
	rel string
	e   Entry
}

// scan records everything under root. Contents not already known through prev
// are copied into the object store.
func (v *Vault) scan(ctx context.Context, prev index) (index, error) {
	out := index{Started: time.Now().UnixNano(), Tree: make(Tree, len(prev.Tree))}
	extra := loadIgnore(v.Root)
	var jobs []job
	count := 0

	err := filepath.WalkDir(v.Root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == v.Root {
			return err
		}
		rel, rerr := filepath.Rel(v.Root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			out.Tree[rel] = Entry{Kind: Skipped, Why: "could not be read"}
			return fs.SkipDir
		}
		if ignored(rel, d.Name(), extra) || within(p, v.base) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		count++
		if count > v.Limits.MaxFiles {
			return fmt.Errorf("%w: more than %d files", ErrLimit, v.Limits.MaxFiles)
		}
		fi, err := d.Info()
		if err != nil {
			return nil // vanished while scanning
		}
		e := Entry{Mode: modeOf(fi), Size: fi.Size(), MTime: fi.ModTime().UnixNano(), CTime: ctime(fi)}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(p)
			if err != nil {
				e.Kind, e.Why = Skipped, "link could not be read"
			} else {
				e = Entry{Kind: Link, Target: t}
			}
		case fi.IsDir():
			e = Entry{Kind: Dir, Mode: e.Mode}
		case !fi.Mode().IsRegular():
			e.Kind, e.Why = Skipped, "special file"
			out.Tree[rel] = e
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case e.Size > v.Limits.MaxFile:
			e.Kind, e.Why = Skipped, "too large"
		default:
			e.Kind = File
			if old, ok := prev.Tree[rel]; ok && old.Kind == File && old.Size == e.Size &&
				old.MTime == e.MTime && old.CTime == e.CTime && old.MTime < prev.Started-racyWindow {
				e.Hash = old.Hash
				break
			}
			jobs = append(jobs, job{rel, e})
			return nil
		}
		out.Tree[rel] = e
		return nil
	})
	if err != nil {
		return out, err
	}

	var pack *packWriter
	if len(jobs) >= packFrom {
		if pack, err = v.newPack(); err != nil {
			return out, err
		}
	}
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		copied atomic.Int64
		failed error
		ch     = make(chan job)
	)
	for range min(8, max(2, runtime.NumCPU())) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				hash, n, err := v.store(pack, filepath.Join(v.Root, filepath.FromSlash(j.rel)), j.e.Size)
				total := copied.Add(n)
				mu.Lock()
				switch {
				case errors.Is(err, fs.ErrNotExist):
				case errors.Is(err, errStore):
					failed = err
				case err != nil:
					j.e.Kind, j.e.Why = Skipped, "could not be read"
					out.Tree[j.rel] = j.e
				default:
					j.e.Hash = hash
					out.Tree[j.rel] = j.e
					if total > v.Limits.MaxCopy {
						failed = fmt.Errorf("%w: more than %d MB of new content", ErrLimit, v.Limits.MaxCopy>>20)
					}
				}
				mu.Unlock()
			}
		}()
	}
	for _, j := range jobs {
		mu.Lock()
		stop := failed != nil
		mu.Unlock()
		if stop || ctx.Err() != nil {
			break
		}
		ch <- j
	}
	close(ch)
	wg.Wait()
	if pack != nil {
		// Even after a timeout: what was copied makes the next attempt shorter.
		if err := pack.finish(); err != nil {
			return index{}, err
		}
	}
	if failed != nil {
		return out, failed
	}
	return out, ctx.Err()
}

var (
	errStore  = errors.New("could not write to the unoops store")
	errTooBig = errors.New("file grew past the size limit")
)

// store saves one file, in the pack when there is one and the file is small.
func (v *Vault) store(pack *packWriter, p string, size int64) (string, int64, error) {
	if pack == nil || size > packItem {
		return v.saveFile(p, v.Limits.MaxFile)
	}
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	b, err := io.ReadAll(io.LimitReader(f, packItem+1))
	f.Close()
	if err != nil {
		return "", 0, err
	}
	if len(b) > packItem { // it grew since it was listed
		return v.saveFile(p, v.Limits.MaxFile)
	}
	return pack.add(b)
}

// saveFile copies one file into the object store and returns its hash and the
// number of new bytes stored. limit < 0 means no size limit.
func (v *Vault) saveFile(p string, limit int64) (string, int64, error) {
	in, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Join(v.home, "tmp"), "obj-")
	if err != nil {
		return "", 0, fmt.Errorf("%w: %v", errStore, err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	h := sha256.New()
	r := &readErr{r: in}
	var src io.Reader = r
	if limit >= 0 {
		src = io.LimitReader(r, limit+1)
	}
	n, err := io.Copy(io.MultiWriter(tmp, h), src)
	if r.err != nil {
		return "", 0, r.err
	}
	if err != nil {
		return "", 0, fmt.Errorf("%w: %v", errStore, err)
	}
	if limit >= 0 && n > limit {
		return "", 0, errTooBig
	}
	if err := tmp.Close(); err != nil {
		return "", 0, fmt.Errorf("%w: %v", errStore, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	dst := v.object(sum)
	if fi, err := os.Stat(dst); err == nil && fi.Size() == n {
		return sum, 0, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", 0, fmt.Errorf("%w: %v", errStore, err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		// Another worker may have just stored the same content.
		if fi, serr := os.Stat(dst); serr == nil && fi.Size() == n {
			return sum, 0, nil
		}
		return "", 0, fmt.Errorf("%w: %v", errStore, err)
	}
	return sum, n, nil
}

// readErr remembers read failures so they can be told apart from write ones.
type readErr struct {
	r   io.Reader
	err error
}

func (r *readErr) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// Change is one path that differs between two trees.
type Change struct {
	Path          string
	Before, After *Entry // nil when the path did not exist
}

// Diff lists what changed from a to b, sorted by path.
func Diff(a, b Tree) []Change {
	var out []Change
	for p, x := range a {
		x := x
		if y, ok := b[p]; !ok {
			out = append(out, Change{p, &x, nil})
		} else if !x.Same(y) {
			out = append(out, Change{p, &x, &y})
		}
	}
	for p, y := range b {
		if _, ok := a[p]; !ok {
			y := y
			out = append(out, Change{p, nil, &y})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
