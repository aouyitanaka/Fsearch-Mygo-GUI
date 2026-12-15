# FSearch GUI

A native desktop front end for [fsearch](https://github.com/noahdunnagan/fsearch),
the whole-disk file search for macOS, written in Go with
[MyGo](https://mygo.egoist.dev/) native UI (no webview).

- **Name** mode: fuzzy, typo-tolerant file names as you type.
- **Content** mode: search inside files through fsearch's trigram index.
- Sortable, resizable table with a **Type** column taken from fsearch's own
  `kind` field (Folder / File / Link). Click a column header to sort, then
  **Relevance** to return to fsearch's original ranking. Down/Up in the search
  box jumps to the results with the first row highlighted and focus on the
  table, so the arrow keys keep navigating it. Double-click or Enter opens a
  file; Space shows it in macOS Quick Look.
- Right-click for *Open*, *Reveal in Finder*, *Delete*, *Copy Name* and
  *Copy Path*. Cmd/Shift-click chooses several rows; every action applies to
  all of them. *Copy Name* copies only the leaf names, *Copy Path* the full
  paths, one per line. *Delete* asks for confirmation and then moves the items
  to the Trash (it does not erase them). Whether a path can be removed is up
  to the system: files without write permission, protected folders or items
  on a volume without a Trash may fail, and the status bar reports the error.
  On macOS 12/13 this uses Finder's AppleScript delete, which may need a
  one-time Automation permission.
- `Esc` steps back one stage at a time: the first press selects the query (so
  typing replaces it), the second clears it and restores the relevance order,
  and a third with an empty query hides the window. ⌘⇧Space (or the menu-bar
  icon) shows the window with the search box focused and its text selected.
- The status bar shows fsearch's own search time, the index size, and progress
  while content is still being indexed.

It talks to the fsearch daemon over its Unix socket
(`~/Library/Application Support/FSearch/fsearch.sock`, JSON lines). If no daemon
is running it starts `fsearch serve` in its own session, so the daemon keeps the
index fresh after the app closes.

## Requirements

- macOS (fsearch is macOS only).
- Go 1.27.3 or later (MyGo v0.9.0 requires it). With `GOTOOLCHAIN=auto`, the
  default, `go` downloads it for you.
- The `fsearch` binary. The packaged `.app` bundles it in
  `Contents/Resources`; for `mygo dev` and tests it is looked for at
  `resources/fsearch` (gitignored — build it yourself), then on `PATH`, at
  `~/.local/bin/fsearch`, or at `$FSEARCH_BIN`:

  ```sh
  git clone https://github.com/noahdunnagan/fsearch
  cd fsearch && cargo build --release
  cp target/release/fsearch /path/to/Fsearch-Mygo-GUI/resources/
  ```

  For local development on the `feat/rescan` checkout, `./local-build.sh`
  (add `--universal` for both slices) builds and signs with the local
  `PingPlace` identity, then runs `fsearch install`, which copies the binary
  to `~/.local/bin/fsearch`. Use `--no-install` if you only want the signed
  build in `target/`.

## Run

```sh
./build-universal.sh  # test + build arm64 and universal (Intel + Apple Silicon) apps/DMGs
go tool mygo dev      # live reload
go tool mygo build    # build/darwin-arm64/*.app and a .dmg
go test -race ./...   # view tests, no window and no daemon needed
```

`build-universal.sh` uses the locally installed Go (`GOTOOLCHAIN=local`; it
never downloads a toolchain), merges and signs `resources/fsearch` from the
per-architecture binaries, and sets `MYGO_LDFLAGS=-macos=12.0.0` so the app also
launches on macOS 12. The app's empty window shows the same query cheat sheet
as the examples below.

**Two signatures, on purpose.** MyGo signs the app and the DMG ad hoc during
the build, so the published DMG opens on any Mac. After the build,
`sign-local.sh` re-signs only the `.app` bundles in `build/` with the local
self-signed certificate `PingPlace` (override with `LOCAL_SIGN_IDENTITY`).
macOS keys Full Disk Access to the code identity, so a fixed identity keeps
the grant across rebuilds; ad hoc apps get a fresh identity each build and
you would have to re-grant it. If the identity is not installed, the script
is a no-op and the ad-hoc app still runs. Run `bash sign-local.sh` alone to
re-sign after replacing an app by hand.

## Things to know

- **The first run indexes the whole disk**, whatever `$HOME` is: about a minute
  and up to ~1 GB of memory (see fsearch's README). Until it finishes, searches
  show fsearch's "indexing" message, and the app searches again by itself when
  the index is ready. Content search becomes available after the names.
- **Full Disk Access**: without it fsearch skips protected folders. Grant it to
  the `fsearch` binary (not this app), as fsearch's README describes.
- **Close hides, Quit exits**: closing the window hides it to the menu bar and
  removes the Dock icon; ⌘⇧Space (or the menu-bar icon) shows it again and
  restores the Dock icon. The fsearch daemon keeps indexing while hidden.
- **Open at Login**: the menu-bar icon's right-click menu has an *Open at
  Login* checkbox. It is turned on the first time the app runs from a real
  `.app` bundle; later choices are kept. On macOS 13+ this registers a login
  item (System Settings › General › Login Items) and may need approval; on
  macOS 12 it writes a launch agent. `mygo dev` has no bundle, so it cannot
  register and leaves the setting untouched.
- **Scan** (menu-bar icon): *Rescan folders…* opens a dialog to paste one
  folder per line; *Rescan everything* re-lists the whole disk; *Rescan
  results* re-scans the distinct folders of the current result list (each
  file's parent, each folder row itself). The bundled fsearch also has
  `fsearch rescan [path...]` with the same behavior. A rescan is independent
  of fsearch's `skipped` file, and a second request while one runs is
  refused instead of stacking two disk crawls. This works around stale
  entries left behind when fsearch misses FSEvents updates (0.2.2).
- **Query syntax** is fsearch's. Examples:
  `fsearch 'readme in:~/Developer'`,
  `fsearch 'type:image size:>5mb mtime:<7d'`,
  `fsearch 'ext:rs regex:fn\s+\w+_dir'`,
  `fsearch 'sym:apply_dir'`,
  `fsearch 'src/**/*.{c,h} !test/ init'`,
  `fsearch 'git:modified in:~/Developer/app'`.
  Words are fuzzy anywhere in a name (two typos in names of 8+ letters);
  several words can spell one name, and accented names match however they were
  stored. Also `'exact`, `^prefix`, `suffix$` and `!exclude`. Filters: `ext:`,
  `type:`, `kind:`, `in:`, `size:`, `mtime:`, `re:`, `path:`, `grep:`, `regex:`,
  `sym:`, `limit:` and `git:` (`modified staged untracked clean tracked ignored
  conflict`). In Content mode, non-filter words are the text searched for;
  matching is smart-case and regexes match within a line, as in ripgrep.
- `TestLiveDaemon` runs against a real daemon and is opt-in
  (`FSEARCH_LIVE=1 go test -run TestLiveDaemon -v`) because of the first-run
  crawl above.
- `SNAPSHOT_DIR=/tmp/shots go test -run TestSnapshot` writes PNGs of the window.

## Layout

| File | |
| --- | --- |
| `main.go` | state, view, search flow (debounce, stale answers dropped) |
| `shell.go` | global shortcut, menu-bar icon, open-at-login, Scan menu, close-to-tray and Dock icon |
| `scan.go` | rescan dialog, path parsing, Scan menu actions |
| `client.go` | fsearch socket client, daemon start-up |
| `format.go` | sizes, dates, counts |
| `trash.go` | move files to the Trash (`/usr/bin/trash`, Finder fallback) |
| `main_test.go` | view tests with a fake searcher |
| `build-universal.sh` | one-shot arm64 + universal build and test |
| `sign-local.sh` | re-sign local apps with the self-signed identity |
| `resources/merge-fsearch.sh` | merge and ad-hoc sign the bundled fsearch |
