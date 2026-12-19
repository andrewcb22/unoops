package vault

import (
	"bufio"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Creating one file per object is slow, badly so on Windows. When a scan finds
// many new files, the small ones are appended to a single pack instead. A pack
// counts only once its index is written, so a crash leaves nothing half valid.

const (
	packFrom = 64      // new files in one scan that make a pack worthwhile
	packItem = 1 << 20 // larger files always get an object of their own
)

type span struct{ Off, Len int64 }

type location struct {
	pack string
	span
}

func (v *Vault) packPath(name, ext string) string {
	return filepath.Join(v.home, "packs", name+ext)
}

// packs loads the index of every finished pack.
func (v *Vault) packs() (map[string]map[string]span, error) {
	des, err := os.ReadDir(filepath.Join(v.home, "packs"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := map[string]map[string]span{}
	for _, d := range des {
		name, ok := strings.CutSuffix(d.Name(), ".idx")
		if !ok {
			continue
		}
		f, err := os.Open(v.packPath(name, ".idx"))
		if err != nil {
			return nil, err
		}
		m := map[string]span{}
		err = gob.NewDecoder(f).Decode(&m)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("damaged pack index %s: %w", name, err)
		}
		out[name] = m
	}
	return out, nil
}

// located returns where each packed object is, reading the indexes once.
func (v *Vault) located() (map[string]location, error) {
	v.packMu.Lock()
	defer v.packMu.Unlock()
	if v.where != nil {
		return v.where, nil
	}
	ps, err := v.packs()
	if err != nil {
		return nil, err
	}
	m := map[string]location{}
	for name, idx := range ps {
		for h, s := range idx {
			m[h] = location{name, s}
		}
	}
	v.where = m
	return m, nil
}

type section struct {
	io.Reader
	io.Closer
}

// openObject opens saved content, wherever it is.
func (v *Vault) openObject(h string) (io.ReadCloser, error) {
	f, err := os.Open(v.object(h))
	if err == nil {
		return f, nil
	}
	m, perr := v.located()
	if perr != nil {
		return nil, perr
	}
	l, ok := m[h]
	if !ok {
		return nil, err
	}
	p, err := os.Open(v.packPath(l.pack, ".pack"))
	if err != nil {
		return nil, err
	}
	return section{io.NewSectionReader(p, l.Off, l.Len), p}, nil
}

type packWriter struct {
	v    *Vault
	mu   sync.Mutex
	f    *os.File
	w    *bufio.Writer
	off  int64
	idx  map[string]span
	have map[string]location
}

func (v *Vault) newPack() (*packWriter, error) {
	have, err := v.located()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errStore, err)
	}
	if err := os.MkdirAll(filepath.Join(v.home, "packs"), 0o700); err != nil {
		return nil, fmt.Errorf("%w: %v", errStore, err)
	}
	f, err := os.CreateTemp(filepath.Join(v.home, "packs"), "p*.pack")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errStore, err)
	}
	return &packWriter{v: v, f: f, w: bufio.NewWriterSize(f, 1<<20), idx: map[string]span{}, have: have}, nil
}

// add stores b and returns its hash and the number of new bytes.
func (p *packWriter) add(b []byte) (string, int64, error) {
	s := sha256.Sum256(b)
	h := hex.EncodeToString(s[:])
	if _, ok := p.have[h]; ok {
		return h, 0, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.idx[h]; ok {
		return h, 0, nil
	}
	if _, err := p.w.Write(b); err != nil {
		return "", 0, fmt.Errorf("%w: %v", errStore, err)
	}
	n := int64(len(b))
	p.idx[h] = span{p.off, n}
	p.off += n
	return h, n, nil
}

// finish makes the pack valid. An empty pack is thrown away.
func (p *packWriter) finish() error {
	err := p.w.Flush()
	if err == nil {
		err = p.f.Sync()
	}
	if cerr := p.f.Close(); err == nil {
		err = cerr
	}
	if err == nil && len(p.idx) > 0 {
		name := strings.TrimSuffix(filepath.Base(p.f.Name()), ".pack")
		if err = saveGob(p.v.packPath(name, ".idx"), p.idx); err == nil {
			p.v.packMu.Lock()
			p.v.where = nil
			p.v.packMu.Unlock()
			return nil
		}
	}
	_ = os.Remove(p.f.Name())
	if err != nil {
		return fmt.Errorf("%w: %v", errStore, err)
	}
	return nil
}

// gcPacks deletes packs without live objects and shrinks those that are
// mostly dead.
func (v *Vault) gcPacks(live map[string]bool) error {
	ps, err := v.packs()
	if err != nil {
		return err
	}
	drop := func(name string) {
		// Index first: a pack without one is already invalid.
		if os.Remove(v.packPath(name, ".idx")) == nil {
			_ = os.Remove(v.packPath(name, ".pack"))
		}
	}
	defer func() {
		v.packMu.Lock()
		v.where = nil
		v.packMu.Unlock()
	}()
	for name, idx := range ps {
		var used, total int64
		keep := map[string]span{}
		for h, s := range idx {
			total += s.Len
			if live[h] {
				keep[h] = s
				used += s.Len
			}
		}
		if len(keep) == 0 {
			drop(name)
			continue
		}
		if used*2 > total {
			continue
		}
		if err := v.repack(name, keep); err != nil {
			return err
		}
		drop(name)
	}
	// Packs left without an index by a crash.
	des, err := os.ReadDir(filepath.Join(v.home, "packs"))
	if err != nil {
		return nil
	}
	for _, d := range des {
		if name, ok := strings.CutSuffix(d.Name(), ".pack"); ok {
			if _, err := os.Stat(v.packPath(name, ".idx")); errors.Is(err, fs.ErrNotExist) {
				_ = os.Remove(v.packPath(name, ".pack"))
			}
		}
	}
	return nil
}

func (v *Vault) repack(name string, keep map[string]span) error {
	old, err := os.Open(v.packPath(name, ".pack"))
	if err != nil {
		return err
	}
	defer old.Close()
	w, err := v.newPack()
	if err != nil {
		return err
	}
	w.have = nil // everything here is already stored, in the pack being replaced
	for h, s := range keep {
		b := make([]byte, s.Len)
		_, err := io.ReadFull(io.NewSectionReader(old, s.Off, s.Len), b)
		if err == nil {
			var got string
			if got, _, err = w.add(b); err == nil && got != h {
				err = fmt.Errorf("pack %s is damaged", name)
			}
		}
		if err != nil {
			w.f.Close()
			_ = os.Remove(w.f.Name())
			return err // the old pack stays
		}
	}
	return w.finish()
}
