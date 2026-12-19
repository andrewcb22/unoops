# unoops

**Ctrl+Z for your terminal.** You, or your AI agent, ran the wrong command. Type `unoops`.

![unoops restoring a deleted folder](docs/demo.gif)

```console
$ rm -rf photos .env
$ unoops
Undo #1  rm -rf photos .env  (just now, in ~/project)
  + restore .env
  + restore photos/
  + restore photos/1.jpg
  + restore photos/2.jpg
Restore 4 paths? [y/N] y
✓ 4 paths restored. Changed your mind? unoops redo
```

- **Any command.** `rm`, `mv`, `sed -i`, a build script, `> file`, an agent's shell call. It watches the folder, not the command.
- **Files Git doesn't know about.** Untracked and ignored files such as `.env` are covered too.
- **Shows before it touches.** You see every change, then confirm.
- **Your later work is safe.** A file you edited after the command is left alone, unless you pass `--force`.
- **Undo the undo.** `unoops redo`.
- One small binary, no dependencies, no network, no account. Windows, macOS and Linux.

## Install

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/andrewcb22/unoops/main/install.sh | sh
```

Windows, in PowerShell:

```powershell
irm https://raw.githubusercontent.com/andrewcb22/unoops/main/install.ps1 | iex
```

Both check the download against its published SHA-256 and install for your user only, without administrator rights. You can also get the files from [Releases](https://github.com/andrewcb22/unoops/releases), or use `go install github.com/andrewcb22/unoops@latest` (Go 1.25+).

Then add one line to your shell's startup file and open a new terminal:

| Shell | File | Line |
|---|---|---|
| Bash | `~/.bashrc` | `eval "$(unoops init bash)"` |
| Zsh | `~/.zshrc` | `eval "$(unoops init zsh)"` |
| PowerShell | `$PROFILE` | `Invoke-Expression (& unoops init powershell \| Out-String)` |

On Windows, if `$PROFILE` doesn't load because scripts are disabled, run `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned`.

To uninstall, remove that line and delete the program and the [history folder](#privacy).

### AI agents

Agents usually run commands without loading your shell setup. Have them prefix risky commands instead:

```sh
unoops run -- npm run migrate
```

`run` refuses to start the command if the folder can't be protected.

## Use

```
unoops                 undo the last command that changed files here
unoops 12              undo command #12
unoops redo            bring back what the last undo reverted
unoops log             list the commands that changed files here
unoops show 12         list what #12 changed
unoops status          tell whether this folder is protected
unoops forget          delete all history of this folder
```

`-y` skips the question, `-n` only previews, `--force` also reverts files that changed again later.

## What it can't do

Read this before you trust it.

- **It protects one folder, not your whole computer:** the Git repository you're in, or the current folder if there is none. Files a command changes elsewhere are not covered. Your home folder itself, anything above it, and system folders are refused; `unoops status` tells you where you stand.
- **These are never saved:** `.git`, `.hg`, `.svn`, `node_modules`, `venv`, `.venv`, `__pycache__`, and whatever you list in `.unoopsignore`.
- **Big files are skipped:** over 100 MB each. Folders over 50,000 files, or with more than 2 GB of new content at once, are not protected, and it says so.
- **It only undoes files.** Not a sent e-mail, a `git push`, a dropped database or a killed process.
- **It can't tell who changed what.** If you edit files while a long command runs, undoing that command includes those edits. It warns you after 5 minutes.
- **It is not a backup.** History lives on the same disk for up to 30 days or 200 commands.

## Speed

It looks at the folder before and after each command. Commands that only read, like `ls` and `git status`, are let through in about 16 ms.

Measured on an older laptop (i7-7700HQ, Windows 11, antivirus on), median of 7 runs:

| Files in the folder | Before each command | After each command |
|---|---|---|
| 1,000 | 59 ms | 59 ms |
| 10,000 | 181 ms | 238 ms |
| 40,000 | 290 ms | 330 ms |

The first command in a folder copies everything once. For 10,000 files that took 0.9 s, or 21 s when the files were brand new and the antivirus had never seen them. If it takes over 15 seconds it stops, tells you that command is not protected, and continues on the next one.

## Privacy

Nothing leaves your machine. But the history holds **copies of your files, including secrets like `.env`, and the text of your commands**. It is readable only by your user on macOS and Linux, and sits in your user profile on Windows:

- Windows: `%LOCALAPPDATA%\unoops`
- macOS and Linux: `~/.local/share/unoops`

Start a command with a space to keep its text out of the log. `unoops forget` deletes a folder's history.

## Settings

| Variable | Default | |
|---|---|---|
| `UNOOPS_HOME` | see above | where history is kept |
| `UNOOPS_MAX_FILE_MB` | 100 | largest file saved |
| `UNOOPS_MAX_FILES` | 50000 | most files in a folder |
| `UNOOPS_MAX_TOTAL_MB` | 2048 | most new content in one snapshot |
| `UNOOPS_TIMEOUT` | 15 | seconds before giving up on a snapshot |

## How it works

A shell hook calls `unoops` right before and right after each command. Each time it records the state of every file, reading only those whose size or timestamps moved, and stores contents by their SHA-256. Undoing compares the two states and reverts only the paths that command changed. Content is verified before it replaces anything, the current state is saved first, and writes cannot escape the folder, even through a symlink.

## Development

```sh
go test ./...
go build . && test/hooks.sh ./unoops bash   # or zsh; test/hooks.ps1 on PowerShell
```

[MIT](LICENSE)
