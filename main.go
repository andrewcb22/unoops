// unoops is Ctrl+Z for your terminal.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/andrewcb22/unoops/internal/shell"
	"github.com/andrewcb22/unoops/internal/vault"
)

var version = "dev"

const usage = `unoops - Ctrl+Z for your terminal

  unoops                 undo the last command that changed files here
  unoops <number>        undo a specific command from the log
  unoops redo            bring back what the last undo reverted
  unoops log             list the commands that changed files here
  unoops show <number>   list what a command changed

  unoops run -- <cmd>    run one command with protection, without shell setup
  unoops init <shell>    print the setup for bash, zsh or powershell
  unoops status          tell whether this folder is protected
  unoops gc              delete old history now
  unoops forget          delete all history of this folder

Options for undo and redo:
  -y, --yes       do not ask
  -n, --dry-run   only show what would happen
  --force         also revert files that changed again afterwards
`

type opts struct{ yes, dry, force bool }

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "hook-before":
			hookBefore()
			return
		case "hook-after":
			if len(args) > 1 {
				hookAfter(args[1])
			}
			return
		case "run":
			os.Exit(run(args[1:]))
		}
	}
	if err := cli(args); err != nil {
		fmt.Fprintln(os.Stderr, "unoops:", err)
		os.Exit(1)
	}
}

func cli(args []string) error {
	var o opts
	var rest []string
	for _, a := range args {
		switch a {
		case "-y", "--yes":
			o.yes = true
		case "-n", "--dry-run":
			o.dry = true
		case "--force":
			o.force = true
		case "-h", "--help":
			rest = append(rest, "help")
		default:
			if strings.HasPrefix(a, "-") && a != "--version" {
				return fmt.Errorf("unknown option %s (see unoops help)", a)
			}
			rest = append(rest, a)
		}
	}
	cmd := ""
	if len(rest) > 0 {
		cmd = rest[0]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	switch cmd {
	case "":
		return undo(ctx, 0, o)
	case "help":
		fmt.Print(usage)
		return nil
	case "version", "--version":
		fmt.Println("unoops", buildVersion())
		return nil
	case "init":
		if len(rest) != 2 {
			return errors.New("usage: unoops init bash|zsh|powershell")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		s, err := shell.Init(rest[1], exe)
		if err != nil {
			return err
		}
		fmt.Print(s)
		return nil
	case "redo":
		return redo(ctx, o)
	case "log":
		return showLog()
	case "show":
		if len(rest) != 2 {
			return errors.New("usage: unoops show <number>")
		}
		id, err := number(rest[1])
		if err != nil {
			return err
		}
		return undo(ctx, id, opts{dry: true})
	case "status":
		return status()
	case "gc":
		return each(func(v *vault.Vault) error { return v.GC() })
	case "forget":
		v, err := current()
		if err != nil {
			return err
		}
		if !o.yes && !ask("Delete all unoops history of "+clean(v.Root)+"? Your files are not touched.") {
			return errors.New("nothing was deleted")
		}
		return v.Forget()
	}
	id, err := number(cmd)
	if err != nil {
		return fmt.Errorf("unknown command %q (see unoops help)", cmd)
	}
	return undo(ctx, id, o)
}

func number(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%q is not a command number", s)
	}
	return n, nil
}

func buildVersion() string {
	if version == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			return bi.Main.Version
		}
	}
	return version
}

// ---- recording ----

func timeout() time.Duration {
	if n, err := strconv.Atoi(os.Getenv("UNOOPS_TIMEOUT")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 15 * time.Second
}

// begin snapshots the folder. Being unable to protect is never a reason to
// stop the user's command, so problems are only reported.
func begin(cwd, cmd string, limit time.Duration) (*vault.Vault, int) {
	root, err := vault.FindRoot(cwd)
	if err != nil {
		return nil, 0
	}
	v, err := vault.Open(root)
	if err != nil || v.Paused() {
		return nil, 0
	}
	if strings.HasPrefix(cmd, " ") {
		cmd = "(not shown: kept out of the shell history)"
	}
	ctx := context.Background()
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	t := time.Now()
	op, err := v.Begin(ctx, cmd)
	switch {
	case err == nil:
		v.SetPaused(false)
		if d := time.Since(t); d > 2*time.Second {
			fmt.Fprintf(os.Stderr, "unoops: snapshot of %s took %.1fs; the next ones are much faster\n", clean(root), d.Seconds())
		}
		return v, op.ID
	case errors.Is(err, vault.ErrLimit):
		v.SetPaused(true)
		fmt.Fprintf(os.Stderr, "unoops: NOT protecting %s: %v. List big folders in %s, or raise the limits.\n", clean(root), err, vault.IgnoreFile)
	case errors.Is(err, context.DeadlineExceeded):
		fmt.Fprintln(os.Stderr, "unoops: still copying this folder for the first time; this command is NOT protected")
	default:
		fmt.Fprintln(os.Stderr, "unoops: this command is NOT protected:", err)
	}
	return nil, 0
}

func end(v *vault.Vault, id int) (vault.Op, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*timeout())
	defer cancel()
	op, err := v.End(ctx, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "unoops: could not record what the command changed (try: unoops %d): %v\n", id, err)
		return op, false
	}
	return op, op.Changes > 0
}

func hookBefore() {
	cmd := os.Getenv("UNOOPS_CMD")
	if os.Getenv("UNOOPS_PARTIAL") == "" && shell.ReadOnly(cmd) {
		return
	}
	if f := strings.Fields(cmd); len(f) > 0 && strings.TrimSuffix(filepath.Base(f[0]), ".exe") == "unoops" {
		return
	}
	cwd := os.Getenv("UNOOPS_CWD")
	if cwd == "" {
		var err error
		if cwd, err = os.Getwd(); err != nil {
			return
		}
	}
	if v, id := begin(cwd, cmd, timeout()); v != nil {
		fmt.Printf("%s:%d\n", v.Key(), id)
	}
}

func hookAfter(token string) {
	k, n, _ := strings.Cut(strings.TrimSpace(token), ":")
	id, err := strconv.Atoi(n)
	if err != nil {
		return
	}
	if v, err := vault.OpenKey(k); err == nil {
		end(v, id)
	}
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "unoops: usage: unoops run -- <command> [arguments]")
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "unoops:", err)
		return 1
	}
	v, id := begin(cwd, strings.Join(args, " "), 0)
	if v == nil {
		fmt.Fprintln(os.Stderr, "unoops: refusing to run without protection")
		return 125
	}
	// Ctrl+C belongs to the child; stay alive to record what it left behind.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	c := exec.Command(args[0], args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = c.Run()
	if op, changed := end(v, id); changed {
		fmt.Fprintf(os.Stderr, "unoops: %s changed. To revert: unoops %d\n", plural(op.Changes, "path"), id)
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		if ee.ExitCode() < 0 {
			return 130
		}
		return ee.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "unoops:", err)
	return 127
}

// ---- history ----

func vaults() ([]*vault.Vault, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("the current folder no longer exists; go to its parent and try again: %w", err)
	}
	return vault.Nearby(cwd), nil
}

func each(f func(*vault.Vault) error) error {
	vs, err := vaults()
	for _, v := range vs {
		if err := f(v); err != nil {
			return err
		}
	}
	return err
}

// current picks the vault with the most recent activity among those covering
// the working folder.
func current() (*vault.Vault, error) {
	vs, err := vaults()
	if err != nil {
		return nil, err
	}
	var best *vault.Vault
	var when time.Time
	for _, v := range vs {
		if ops, err := v.Ops(); err == nil && len(ops) > 0 && (best == nil || ops[0].Started.After(when)) {
			best, when = v, ops[0].Started
		}
	}
	if best == nil {
		cwd, _ := os.Getwd()
		if _, err := vault.FindRoot(cwd); err != nil {
			return nil, err
		}
		return nil, errors.New("no recorded changes in this folder yet (is the shell set up? see unoops help)")
	}
	return best, nil
}

func undo(ctx context.Context, id int, o opts) error {
	v, err := current()
	if err != nil {
		return err
	}
	var op vault.Op
	if id == 0 {
		ok := false
		if op, ok = v.Undoable(); !ok {
			return errors.New("nothing left to undo here")
		}
		if ops, _ := v.Ops(); len(ops) > 0 && ops[0].ID > op.ID && !ops[0].Finished() &&
			time.Since(ops[0].Started) > 3*time.Second { // younger than that, it is this very command
			fmt.Printf("Note: #%d (%s) is newer but still running, or was interrupted. To undo it: unoops %d\n\n",
				ops[0].ID, short(ops[0].Cmd), ops[0].ID)
		}
	} else if op, err = v.Op(id); err != nil {
		return err
	}
	if op.Kind != vault.KindRun && !o.dry {
		return fmt.Errorf("#%d is itself an undo; use unoops redo", op.ID)
	}
	return revert(ctx, v, op, o)
}

func redo(ctx context.Context, o opts) error {
	v, err := current()
	if err != nil {
		return err
	}
	op, ok := v.Redoable()
	if !ok {
		return errors.New("nothing to redo here")
	}
	return revert(ctx, v, op, o)
}

func revert(ctx context.Context, v *vault.Vault, op vault.Op, o opts) error {
	p, err := v.Plan(ctx, op)
	if err != nil {
		return err
	}
	verb := "Undo"
	if p.Redo {
		verb = "Redo"
	}
	fmt.Printf("%s #%d  %s  (%s, in %s)\n", verb, op.ID, short(op.Cmd), ago(op.Started), place(v.Root))
	if op.Finished() {
		if d := op.Ended.Sub(op.Started); d > 5*time.Minute && op.Kind == vault.KindRun {
			fmt.Printf("  Careful: it ran for %s, so this includes every change made meanwhile, even by you.\n", d.Round(time.Minute))
		}
	}
	printSteps(p, o.force)
	n := p.Count(vault.Apply)
	if o.force {
		n += p.Count(vault.Conflict)
	}
	if o.dry {
		return nil
	}
	if op.Undone {
		return fmt.Errorf("#%d has already been undone", op.ID)
	}
	if n == 0 {
		return errors.New("nothing to restore")
	}
	if !o.yes && !ask(fmt.Sprintf("Restore %s?", plural(n, "path"))) {
		return errors.New("cancelled, nothing was touched")
	}
	p, fails, err := v.Restore(ctx, op, o.force)
	if err != nil {
		return err
	}
	for _, f := range fails {
		fmt.Fprintf(os.Stderr, "  failed  %s: %v\n", clean(f.Path), f.Err)
	}
	done := p.Count(vault.Apply) - len(fails)
	if len(fails) > 0 {
		return fmt.Errorf("%s restored, %d failed; fix the cause and run it again", plural(done, "path"), len(fails))
	}
	fmt.Printf("✓ %s restored", plural(done, "path"))
	if !p.Redo {
		fmt.Print(". Changed your mind? unoops redo")
	}
	fmt.Println()
	return nil
}

func printSteps(p *vault.Plan, force bool) {
	const most = 15
	shown := 0
	for _, s := range p.Steps {
		what, note := "", ""
		switch {
		case s.Verdict == vault.Done:
			continue
		case s.Verdict == vault.Lost && s.Before != nil && s.Before.Kind == vault.Skipped:
			what, note = "! lost   ", "  ("+s.Before.Why+", was never saved)"
		case s.Verdict == vault.Lost:
			what, note = "! keep   ", "  (not saved, so it will not be touched)"
		case s.Verdict == vault.Conflict && !force:
			what, note = "! skip   ", "  (changed again afterwards; --force to revert anyway)"
		case s.Before == nil:
			what = "- remove "
		case s.Now == nil:
			what = "+ restore"
		default:
			what = "~ revert "
		}
		// Problems are always listed; the rest is cut short.
		if shown++; shown > most && s.Verdict == vault.Apply {
			continue
		}
		slash := ""
		if (s.Before != nil && s.Before.Kind == vault.Dir) || (s.Before == nil && s.After.Kind == vault.Dir) {
			slash = "/"
		}
		fmt.Printf("  %s %s%s%s\n", what, clean(s.Path), slash, note)
	}
	if shown > most {
		fmt.Printf("  %s in total\n", plural(shown, "path"))
	}
}

func showLog() error {
	v, err := current()
	if err != nil {
		return err
	}
	ops, err := v.Ops()
	if err != nil {
		return err
	}
	fmt.Println(place(v.Root))
	for i, o := range ops {
		if i == 30 {
			fmt.Printf("  and %d older\n", len(ops)-i)
			break
		}
		state := plural(o.Changes, "path")
		if !o.Finished() {
			state = "running or interrupted"
		}
		cmd := short(o.Cmd)
		switch {
		case o.Kind != vault.KindRun:
			cmd = fmt.Sprintf("unoops %s of #%d", o.Kind, o.Of)
		case o.Undone:
			state += ", undone"
		}
		fmt.Printf("  #%-4d %-12s %s  (%s)\n", o.ID, ago(o.Started), cmd, state)
	}
	return nil
}

func status() error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := vault.FindRoot(cwd)
	if err != nil {
		return err
	}
	v, err := vault.Open(root)
	if err != nil {
		return err
	}
	fmt.Println("Folder:   ", place(root))
	if v.Paused() {
		fmt.Println("Protected: no, it is over the limits; retried hourly")
	} else if ops, _ := v.Ops(); len(ops) == 0 {
		fmt.Println("Protected: not yet, no command recorded changes here")
	} else {
		fmt.Printf("Protected: yes, %s in the log\n", plural(len(ops), "command"))
	}
	fmt.Printf("History:   %.1f MB\n", float64(v.Usage())/(1<<20))
	return nil
}

// ---- output ----

func ask(q string) bool {
	fmt.Print(q + " [y/N] ")
	s, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err == io.EOF && s == "" {
		fmt.Println()
	}
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "y" || s == "yes"
}

func plural(n int, s string) string {
	if n == 1 {
		return "1 " + s
	}
	return fmt.Sprintf("%d %ss", n, s)
}

// clean keeps file names and commands from sending control codes to the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, s)
}

// place shows a folder, with the home folder shortened to ~.
func place(p string) string {
	if h, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(h, p); err == nil && filepath.IsLocal(rel) {
			p = filepath.Join("~", rel)
		}
	}
	return clean(p)
}

func short(s string) string {
	r := []rune(clean(strings.Join(strings.Fields(s), " ")))
	if len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return string(r)
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}
