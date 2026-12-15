package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	modeName = iota
	modeContent
)

const (
	resultLimit = 500
	// debounce is how long typing pauses before a search starts, so a burst
	// of keystrokes costs one query.
	debounce = 120 * time.Millisecond
	// contentDebounce is longer: a content search reads files.
	contentDebounce = 350 * time.Millisecond
)

var searchIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg>`))

// row is one line of the results table: a file found by name, or one
// matching line of a file found by content.
type row struct {
	// Key is unique per row: Content mode can show several lines of the
	// same file, and MyGo requires distinct element keys for table rows.
	Key   string
	Path  string
	Dir   string
	Name  string
	Kind  string
	Size  int64
	MTime int64
	Line  int
	Text  string
}

// app is the state the window shows. The view reads it on the main thread;
// searches run elsewhere and change it through win.Update.
type app struct {
	searcher        Searcher
	preview         func(string) error
	previewFallback func(string) error
	copyText        func(string)
	confirm         func(mygo.MessageOptions) (mygo.MessageResult, error)
	trash           func([]string) error
	rescan          func([]string) (bool, bool, error) // started, busy, err
	hide            func()
	win             *mygo.Window
	searchInput     ui.Handle

	query       string
	mode        int
	rescanning  bool // a rescan request is in flight; do not queue another
	selectQuery bool // focus the search box and select its text on the next frame
	escArmed    bool // Esc already selected the query; the next Esc clears it
	focusResult bool // hand the keyboard focus to the results table next frame

	rows     []row
	sorted   []row
	table    ui.ListState
	selected int
	chosen   ui.Selection[string]
	sort     ui.SortOrder

	// pending is when the query last changed and has not been searched yet.
	pending  time.Time
	searchID int
	busy     bool
	err      string
	// notice is a message that is not an error, such as "indexing…".
	notice string
	took   time.Duration
	status Status
	hasSt  bool

	// queued holds changes made without a window; see apply.
	queued []func()
	mu     sync.Mutex
}

func newApp(s Searcher) *app {
	a := &app{
		searcher: s, selected: -1,
		preview: mygo.Shell.PreviewItem, previewFallback: quickLookWithQLManage,
		copyText: mygo.Clipboard.WriteText, confirm: mygo.Dialog.Message, trash: moveToTrash,
	}
	// main() replaces this with the daemon client's Rescan; tests inject a
	// fake so no daemon is needed.
	a.rescan = func([]string) (bool, bool, error) { return false, false, errors.New("rescan unavailable") }
	a.table.Selected = &a.selected
	a.table.Selection = &a.chosen
	a.table.Sort = &a.sort
	a.table.Key = func(i int) any {
		if i >= 0 && i < len(a.sorted) {
			return a.sorted[i].Key
		}
		return ""
	}
	a.table.Label = func(i int) string {
		if i >= 0 && i < len(a.sorted) {
			return a.sorted[i].Name
		}
		return ""
	}
	return a
}

func (a *app) columns() []ui.TableColumn {
	if a.mode == modeContent {
		return []ui.TableColumn{
			{Title: "Name", ID: "name", Width: 200, Sortable: true},
			{Title: "Line", ID: "line", Width: 60, Align: ui.End, Sortable: true},
			{Title: "Match", ID: "text"},
			{Title: "Folder", ID: "dir", Width: 260, Sortable: true},
		}
	}
	return []ui.TableColumn{
		{Title: "Name", ID: "name", Width: 260, MinWidth: 80, Sortable: true},
		{Title: "Type", ID: "kind", Width: 72, Sortable: true},
		{Title: "Folder", ID: "dir", Sortable: true},
		{Title: "Size", ID: "size", Width: 90, Align: ui.End, Sortable: true},
		{Title: "Modified", ID: "mtime", Width: 140, Sortable: true},
	}
}

func (a *app) view(c *ui.Context) {
	a.drain()
	a.tick(c)

	// Escape steps back one stage at a time: select the query, then clear it
	// and restore relevance, then hide the window. Handle it before building
	// the field so the value the input sees is the one from this frame.
	if c.Shortcut(0, ui.KeyEscape) {
		switch {
		case strings.TrimSpace(a.query) != "" && !a.escArmed:
			// First Esc on a query: select it, ready to be typed over.
			a.escArmed = true
			a.selectQuery = true
			a.searchInput.Focus()
		case strings.TrimSpace(a.query) != "":
			// Second Esc: clear the query and go back to fsearch's ranking.
			a.resetQuery()
		default:
			// No query left: hide to the menu bar, also dropping any sort.
			a.sort = ui.SortOrder{}
			a.resort()
			if a.hide != nil {
				a.hide()
			}
		}
	}

	ui.Column(c).Fill().Children(func() {
		a.toolbar(c)
		ui.Divider(c)
		a.results(c).Grow(1)
		ui.Divider(c)
		a.statusBar(c)
	})
}

// tick starts a search once typing has paused, and asks for a frame to
// notice that moment when it is still ahead.
func (a *app) tick(c *ui.Context) {
	if a.pending.IsZero() {
		return
	}
	wait := debounce
	if a.mode == modeContent {
		wait = contentDebounce
	}
	if left := time.Until(a.pending.Add(wait)); left > 0 {
		c.After(left)
		return
	}
	a.pending = time.Time{}
	a.startSearch()
}

func (a *app) toolbar(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Row(c).Padding(10).Gap(10).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).Children(func() {
			ui.Icon(c, searchIcon).FontSize(18).TextColor(t.TextMuted)
			// A bound TextInput, rather than SearchField, exposes the input
			// itself: the global shortcut can focus it and select the query.
			search := ui.TextInput(c.Key("search"), &a.query).
				Label("Search files").Placeholder("Search").Grow(1).
				Bind(&a.searchInput)
			if a.selectQuery {
				a.selectQuery = false
				search.SetTextSelection(0, utf8.RuneCountInString(a.query))
			}
			// Down/Up from the search box jumps into the results and moves
			// the highlight there. OnTextKey is the hook MyGo provides for
			// keys that don't type text (arrows included); taking one keeps
			// it out of the text editor. Once the table has the focus its own
			// arrow handling takes over.
			search.OnTextKey(func(k ui.TextKey) bool {
				if k.Mods != 0 {
					return false
				}
				switch k.Key {
				case ui.KeyDown:
					return a.moveSelection(1)
				case ui.KeyUp:
					return a.moveSelection(-1)
				}
				return false
			})
			if search.Changed() {
				a.escArmed = false
				if strings.TrimSpace(a.query) == "" {
					a.resetQuery()
				} else {
					a.pending = time.Now()
				}
			}
			if search.Submitted() {
				a.pending = time.Time{}
				a.startSearch()
			}
			if a.query != "" {
				if ui.Button(c.Key("clear"), "×").Label("Clear search").Tooltip("Clear search (Esc)").Clicked() {
					a.resetQuery()
				}
			}
		})
		// Column sorting is useful, but MyGo's single-sort header only
		// toggles ascending/descending: there is no click that goes back to
		// the order fsearch ranked the results in. Keep a visible way out.
		if ui.Button(c.Key("relevance"), "Relevance").Label("Reset sort to fsearch's relevance order").Tooltip("Reset sort: back to fsearch's relevance order").Disabled(a.sort.Column == "").Clicked() {
			a.sort = ui.SortOrder{}
			a.resort()
		}
		if ui.Segmented(c, &a.mode, "Name", "Content").Label("Search in").Changed() {
			a.clear()
			a.sort = ui.SortOrder{}
			a.pending = time.Now()
		}
	})
}

func (a *app) clear() {
	a.searchID++
	a.rows, a.sorted = nil, nil
	a.selected = -1
	a.chosen.Clear()
	a.err, a.notice, a.busy = "", "", false
}

// resetQuery empties the search box and returns to the ranking fsearch
// gave us: an empty window should not remember a column sort.
func (a *app) resetQuery() {
	a.query = ""
	a.pending = time.Time{}
	a.sort = ui.SortOrder{}
	a.escArmed = false
	a.clear()
	a.searchInput.Focus()
}

// moveSelection steps the highlighted row from the search box, handing the
// keyboard to the results table on the next frame. The table's own arrow
// handling then continues from this row.
func (a *app) moveSelection(delta int) bool {
	if len(a.sorted) == 0 {
		return false
	}
	a.escArmed = false
	to := a.selected + delta
	if to < 0 {
		to = 0
	}
	if to >= len(a.sorted) {
		to = len(a.sorted) - 1
	}
	a.selected = to
	a.chosen.Clear()
	a.chosen.Add(a.sorted[to].Key)
	a.focusResult = true
	return true
}

// focusSearch is called whenever the window is shown by the global
// shortcut, the menu-bar icon or a Dock activation. Selecting the text
// lets the next keystroke replace the previous query.
func (a *app) focusSearch() {
	a.selectQuery = true
	a.escArmed = false
	a.searchInput.Focus()
}

func (a *app) results(c *ui.Context) ui.Element {
	if strings.TrimSpace(a.query) == "" {
		return a.hint(c)
	}
	if len(a.sorted) == 0 {
		return ui.Column(c).Center().Children(func() {
			switch {
			case a.err != "":
				ui.Text(c, a.err).TextColor(c.Theme().Danger)
			case a.notice != "":
				ui.Text(c, a.notice).TextColor(c.Theme().TextMuted)
			case a.busy:
				ui.Spinner(c)
			default:
				ui.Text(c, "No results").TextColor(c.Theme().TextMuted)
			}
		})
	}

	rows := a.sorted
	t := c.Theme()
	table := ui.Table(c, &a.table, a.columns(), len(rows), func(i, col int) {
		r := rows[i]
		muted := a.mutedColor(t, r.Key)
		if a.mode == modeContent {
			switch col {
			case 0:
				ui.Text(c, r.Name).SingleLine()
			case 1:
				ui.Textf(c, "%d", r.Line).TextColor(muted)
			case 2:
				ui.Text(c, strings.TrimSpace(r.Text)).SingleLine()
			case 3:
				ui.Text(c, r.Dir).SingleLine().TextColor(muted)
			}
			return
		}
		switch col {
		case 0:
			ui.Text(c, r.Name).SingleLine()
		case 1:
			ui.Text(c, kindLabel(r.Kind)).TextColor(muted)
		case 2:
			ui.Text(c, r.Dir).SingleLine().TextColor(muted)
		case 3:
			if isDirKind(r.Kind) {
				ui.Text(c, "—").TextColor(muted)
			} else {
				ui.Text(c, formatSize(r.Size)).TextColor(muted)
			}
		case 4:
			ui.Text(c, formatTime(r.MTime)).TextColor(muted)
		}
	}).Label("Results")

	// Down/Up pressed in the search box set focusResult; now that the table
	// exists this frame, hand the keyboard to it so its own arrow keys keep
	// moving the highlighted row.
	if a.focusResult {
		a.focusResult = false
		a.table.Focus(c)
	}

	if table.Changed() && a.sortChanged() {
		a.resort()
	}
	if table.Submitted() {
		if p, ok := a.path(a.selected); ok {
			a.open(p)
		}
	}
	return table.ContextMenu(a.resultMenu).HandleInput(func(ev ui.InputEvent) bool {
		// Finder's space bar is Quick Look, not paging. Only take the key
		// when the results table itself has the focus and a row to show;
		// text fields still type their spaces.
		if ev.Kind != ui.InputKeyDown || ev.Mods != 0 || ev.Repeat || ev.Key != ui.KeySpace {
			return false
		}
		return a.quickLook()
	})
}

// resultMenu fills m with the items acting on the chosen rows, which a
// right-click outside them reduces to the row clicked.
func (a *app) resultMenu(m *ui.Menu) {
	paths := a.chosenPaths()
	has := len(paths) > 0
	if m.Item("Open").Disabled(!has).Chosen() {
		for _, p := range paths {
			a.open(p)
		}
	}
	if m.Item("Reveal in Finder").Disabled(!has).Chosen() {
		for _, p := range paths {
			a.reveal(p)
		}
	}
	m.Separator()
	if m.Item("Delete").Disabled(!has).Tooltip("Move the selected items to the Trash").Danger().Chosen() {
		go a.deleteChosen(paths)
	}
	m.Separator()
	if m.Item("Copy Name").Disabled(!has).Chosen() {
		a.copyText(strings.Join(chosenNames(paths), "\n"))
	}
	if m.Item("Copy Path").Disabled(!has).Chosen() {
		a.copyText(strings.Join(paths, "\n"))
	}
}

// chosenNames keeps just the leaf name of every chosen path. Several hits
// in different folders can share a name, so names are not deduplicated.
func chosenNames(paths []string) []string {
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	return names
}

// deleteChosen asks once, then moves all chosen rows to the Trash. Whether a
// path can actually be removed is left to the system: permissions vary per
// file, and the error is reported instead of guessing from file metadata.
func (a *app) deleteChosen(paths []string) {
	live := make([]string, 0, len(paths))
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			live = append(live, p)
		}
	}
	if len(live) == 0 {
		a.apply(func() { a.err = "Selected items no longer exist" })
		return
	}

	names := chosenNames(live)
	detail := strings.Join(names, "\n")
	if len(names) > 8 {
		detail = strings.Join(names[:8], "\n") + fmt.Sprintf("\n…and %d more", len(names)-8)
	}
	res, err := a.confirm(mygo.MessageOptions{
		Parent:             a.win,
		Type:               mygo.MessageWarning,
		Title:              "Move to Trash",
		Message:            fmt.Sprintf("Move %d selected item(s) to the Trash?", len(live)),
		Detail:             detail,
		Buttons:            []string{"Cancel", "Move to Trash"},
		DefaultButton:      0,
		CancelButton:       0,
		DestructiveButtons: []int{1},
	})
	if err != nil || res.Button != 1 {
		return
	}

	err = a.trash(live)
	// Index results can lag a deletion. Only drop rows the system confirms
	// are gone; a failed item stays in the list with the error shown.
	removed := make([]string, 0, len(live))
	for _, p := range live {
		if _, statErr := os.Lstat(p); os.IsNotExist(statErr) {
			removed = append(removed, p)
		}
	}
	a.apply(func() {
		if len(removed) > 0 {
			gone := make(map[string]bool, len(removed))
			for _, p := range removed {
				gone[p] = true
			}
			rows := a.rows[:0]
			for _, r := range a.rows {
				if !gone[r.Path] {
					rows = append(rows, r)
				}
			}
			a.rows = rows
			a.resort()
			a.selected = -1
			a.chosen.Clear()
		}
		if err != nil {
			a.err = "Move to Trash failed: " + err.Error()
			return
		}
		a.err = ""
		if len(removed) > 0 {
			a.notice = fmt.Sprintf("Moved %d item(s) to the Trash", len(removed))
		}
	})
}

// chosenPaths returns the paths of the rows chosen, in the order the
// table shows them.
// mutedColor is the color for secondary table text. On a highlighted row
// MyGo paints the cell with AccentText (white on blue); a fixed TextMuted
// would override that and stay dark, unreadable on the highlight.
func (a *app) mutedColor(t *ui.Theme, key string) ui.Color {
	if a.chosen.Has(key) {
		return t.AccentText
	}
	return t.TextMuted
}

func (a *app) chosenPaths() []string {
	var paths []string
	seen := make(map[string]bool)
	for _, r := range a.sorted {
		if a.chosen.Has(r.Key) && !seen[r.Path] {
			seen[r.Path] = true
			paths = append(paths, r.Path)
		}
	}
	return paths
}

// resultDirs returns the distinct folders the current result list lives in:
// for a file its parent, for a directory row the directory itself. Order
// follows the table so a rescan walks them in a predictable sequence.
func (a *app) resultDirs() []string {
	var dirs []string
	seen := make(map[string]bool)
	for _, r := range a.sorted {
		d := r.Dir
		if isDirKind(r.Kind) {
			d = r.Path
		}
		if d != "" && !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// doRescan sends one rescan request. The daemon refuses overlapping scans;
// we also latch locally so a double click cannot queue a second one before
// the daemon's busy answer comes back.
func (a *app) doRescan(paths []string) {
	if a.rescanning {
		a.notice = "A rescan is already running"
		return
	}
	a.rescanning = true
	a.notice = "Scanning…"
	go func() {
		started, busy, err := a.rescan(paths)
		a.apply(func() {
			a.rescanning = false
			switch {
			case err != nil:
				a.err = "Rescan failed: " + err.Error()
				a.notice = ""
			case busy:
				a.notice = "A rescan is already running"
			case started:
				if len(paths) == 0 {
					a.notice = "Full rescan started"
				} else {
					a.notice = fmt.Sprintf("Rescanning %d folders", len(paths))
				}
				a.err = ""
				// Results may change once the scan finishes; re-run the query
				// after a short pause so the list catches up.
				time.AfterFunc(2*time.Second, func() {
					a.apply(func() {
						if strings.TrimSpace(a.query) != "" {
							a.pending = time.Now().Add(-debounce)
						}
					})
				})
			}
		})
	}()
}

func (a *app) hint(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Scroll(c).Fill().Children(func() {
		ui.Column(c).Padding(20, 32).Gap(8).Children(func() {
			ui.Text(c, "Search every file on this Mac").FontSize(20).Bold()
			ui.Text(c, "Type to search by name as you type. Words are fuzzy, and longer ones forgive a typo. Switch to Content to search inside indexed files.").TextColor(t.TextMuted).MaxWidth(760)
			ui.Text(c, "In Terminal, put a query in quotes after fsearch — fsearch 'readme in:~/Developer'. Here, just type the part in quotes.").TextColor(t.TextMuted).MaxWidth(760)

			ui.Divider(c)
			hintHeading(c, "QUICK ACCESS")
			hintRow(c, "⌘⇧Space", "show FSearch from anywhere (menu-bar icon also works)")
			hintRow(c, "Esc", "select the query, press again to clear and restore relevance, once more to hide")
			hintRow(c, "Right-click", "open, reveal, move to Trash, or copy the name/path of every chosen row")
			ui.Text(c, "Showing the window focuses the search box and selects the current query, so typing replaces it. Closing this window hides it to the menu bar and removes its Dock icon; the Dock icon returns when the window shows again. The index keeps updating in the background. Choose Quit from the menu-bar icon to exit.").TextColor(t.TextMuted).MaxWidth(760)

			ui.Divider(c)
			hintHeading(c, "TRY IT")
			hintRow(c, "main", "fuzzy file name")
			hintRow(c, "mian.rs", "one typo is forgiven")
			hintRow(c, "readme in:~/Developer", "inside one folder")
			hintRow(c, "type:image size:>5mb mtime:<7d", "large images changed in the last week")
			hintRow(c, "sym:apply_dir", "where a symbol is defined")
			hintRow(c, "git:modified in:~/Developer/app", "changed files in a repo")
			hintRow(c, "ext:go func", "Content mode: text inside Go files")

			ui.Divider(c)
			hintHeading(c, "QUERY SYNTAX")
			hintRow(c, "ext:rs type:image kind:dir", "extension, file type, kind")
			hintRow(c, "in:~/Developer path:src/", "folder and path fragment")
			hintRow(c, "size:>10m mtime:<7d", "size and modified time")
			hintRow(c, "ext:rs regex:fn\\s+\\w+_dir", "extension and regex inside lines")
			hintRow(c, "re:^TODO grep:apply_dir", "regex on names, text in files")
			hintRow(c, "limit:20", "cap the number of results")
			hintRow(c, "'exact ^prefix suffix$", "exact, starts with, ends with")
			hintRow(c, "!test/ !exclude", "drop paths or words")

			ui.Divider(c)
			hintHeading(c, "MATCHING")
			ui.Text(c, "Words are fuzzy anywhere in a name; two typos are forgiven in names of 8+ letters, and several words can spell one name. Accented names match however they were stored.").TextColor(t.TextMuted).MaxWidth(760)

			ui.Divider(c)
			hintHeading(c, "GLOBS AND GIT")
			hintRow(c, "src/**/*.{c,h} !test/ init", "include and exclude globs")
			hintRow(c, "git:modified", "also: staged untracked clean tracked ignored conflict")

			ui.Divider(c)
			hintHeading(c, "CONTENT SEARCH")
			ui.Text(c, "Content mode is smart-case, and regexes match within a line, as in ripgrep. Text files up to 1 MB (10 MB in git repos) are indexed, minus gitignored paths and heavy assets. Naming a file still greps it directly.").TextColor(t.TextMuted).MaxWidth(760)
			ui.Text(c, "To skip more folders, list one path per line in ~/Library/Application Support/FSearch/content-skip.txt (~ and # comments work).").TextColor(t.TextMuted).MaxWidth(760)

			ui.Divider(c)
			hintHeading(c, "RESULTS")
			ui.Text(c, "Press Down or Up while typing to jump into the results and move the highlight; arrow keys then keep navigating it. Double-click or press Enter to open, or Space to Quick Look the selected file. Click a column header to sort; Relevance returns to fsearch's ranking. Cmd/Shift-click selects several rows; right-click opens, reveals in Finder or copies their paths.").TextColor(t.TextMuted).MaxWidth(760)

			ui.Divider(c)
			hintHeading(c, "FIRST RUN")
			ui.Text(c, "The daemon indexes the whole disk on first launch (about a minute, up to ~1 GB of memory). Searches show the indexing message until it is ready, then retry by themselves. Grant Full Disk Access to the bundled fsearch binary to include protected folders.").TextColor(t.TextMuted).MaxWidth(760)
		})
	})
}

func hintHeading(c *ui.Context, title string) ui.Element {
	return ui.Text(c, title).FontSize(11).Bold().TextColor(c.Theme().TextMuted)
}

// hintRow lines up an example query with what it does, without using a
// mono-spaced font that would look out of place in the native UI. The example
// column grows just enough for longer queries such as the README's filters.
func hintRow(c *ui.Context, example, meaning string) ui.Element {
	w := 190 + len(example)*6
	if w < 210 {
		w = 210
	}
	if w > 360 {
		w = 360
	}
	return ui.Row(c).Gap(10).Children(func() {
		ui.Text(c, example).Width(float32(w)).Bold().SingleLine()
		ui.Text(c, meaning).TextColor(c.Theme().TextMuted)
	})
}

func (a *app) statusBar(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Row(c).Padding(6, 10).Gap(10).Children(func() {
		switch {
		case a.busy:
			ui.Spinner(c)
			ui.Text(c, "Searching…").TextColor(t.TextMuted)
		case a.err != "":
			ui.Text(c, a.err).TextColor(t.Danger).SingleLine()
		case a.notice != "":
			ui.Text(c, a.notice).TextColor(t.TextMuted).SingleLine()
		case strings.TrimSpace(a.query) != "":
			unit := "files"
			if a.mode == modeContent {
				unit = "matches"
			}
			msg := fmt.Sprintf("%d %s", len(a.rows), unit)
			if len(a.rows) >= resultLimit {
				msg = fmt.Sprintf("first %d %s", resultLimit, unit)
			}
			ui.Text(c, msg+" · "+formatDuration(a.took)).TextColor(t.TextMuted)
		}
		ui.Spacer(c)
		if a.hasSt {
			if a.status.ContentPending > 0 {
				ui.Badge(c, fmt.Sprintf("indexing content: %d left", a.status.ContentPending))
			}
			ui.Text(c, fmt.Sprintf("%s files indexed", formatCount(a.status.Entries))).TextColor(t.TextMuted)
		}
	})
}

// startSearch runs the current query on a goroutine. Answers of searches the
// user has typed past are dropped.
func (a *app) startSearch() {
	q := strings.TrimSpace(a.query)
	if q == "" {
		a.clear()
		return
	}
	a.searchID++
	id, mode := a.searchID, a.mode
	a.busy, a.err, a.notice = true, "", ""

	go func() {
		start := time.Now()
		var rows []row
		var err error
		// took is the time fsearch says it spent, which is what the user
		// wants to see; the round trip is the fallback.
		var took time.Duration
		if mode == modeContent {
			var res GrepResult
			if res, err = a.searcher.Grep(q, resultLimit); err == nil {
				rows = grepRows(res, resultLimit)
				took = time.Duration(res.TookUS) * time.Microsecond
			}
		} else {
			var res NameResult
			if res, err = a.searcher.Search(q, resultLimit); err == nil {
				rows = nameRows(res)
				took = time.Duration(res.TookUS) * time.Microsecond
			}
		}
		if took == 0 {
			took = time.Since(start)
		}
		a.apply(func() {
			if id != a.searchID {
				return
			}
			a.busy = false
			a.took = took
			a.selected = -1
			a.chosen.Clear()
			if err != nil {
				a.rows, a.sorted = nil, nil
				var ie *IndexingError
				if asIndexing(err, &ie) {
					a.notice = ie.Message
					a.watchIndexing()
				} else {
					a.err = err.Error()
				}
				return
			}
			a.rows = rows
			a.resort()
		})
		a.refreshStatus()
	}()
}

// watchIndexing searches again once the first index is built.
func (a *app) watchIndexing() {
	go func() {
		for {
			time.Sleep(time.Second)
			st, err := a.searcher.Status()
			if err != nil {
				var ie *IndexingError
				if asIndexing(err, &ie) {
					a.apply(func() { a.notice = ie.Message })
					continue
				}
				return
			}
			a.apply(func() {
				a.status, a.hasSt = st, true
				if a.notice != "" {
					a.notice = ""
					a.pending = time.Now().Add(-debounce)
				}
			})
			return
		}
	}()
}

func (a *app) refreshStatus() {
	st, err := a.searcher.Status()
	if err != nil {
		return
	}
	a.apply(func() { a.status, a.hasSt = st, true })
}

// apply changes the state on the main thread. Without a window, as in tests,
// the change waits in a queue that the next frame drains, which is the same
// thread discipline win.Update gives.
func (a *app) apply(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	a.mu.Lock()
	a.queued = append(a.queued, fn)
	a.mu.Unlock()
}

func (a *app) drain() {
	a.mu.Lock()
	q := a.queued
	a.queued = nil
	a.mu.Unlock()
	for _, fn := range q {
		fn()
	}
}

// idle reports whether no search is waiting, running or unapplied.
func (a *app) idle() bool {
	a.mu.Lock()
	n := len(a.queued)
	a.mu.Unlock()
	return n == 0 && a.pending.IsZero() && !a.busy
}

func (a *app) sortChanged() bool { return true }

// resort orders the rows as the table's sort says; with none, in the order
// fsearch ranked them.
func (a *app) resort() {
	a.sorted = append(a.sorted[:0], a.rows...)
	if a.sort.Column == "" {
		return
	}
	key := func(r row) (string, int64) {
		switch a.sort.Column {
		case "name":
			return strings.ToLower(r.Name), 0
		case "kind":
			return strings.ToLower(kindLabel(r.Kind)), 0
		case "dir":
			return strings.ToLower(r.Dir), 0
		case "size":
			return "", r.Size
		case "mtime":
			return "", r.MTime
		case "line":
			return "", int64(r.Line)
		}
		return "", 0
	}
	sort.SliceStable(a.sorted, func(i, j int) bool {
		si, ni := key(a.sorted[i])
		sj, nj := key(a.sorted[j])
		less := si < sj || (si == sj && ni < nj)
		if a.sort.Descending {
			return si > sj || (si == sj && ni > nj)
		}
		return less
	})
}

func (a *app) path(i int) (string, bool) {
	if i < 0 || i >= len(a.sorted) {
		return "", false
	}
	return a.sorted[i].Path, true
}

func (a *app) quickLook() bool {
	p, ok := a.path(a.selected)
	if !ok {
		return false
	}
	err := a.preview(p)
	// MyGo's Objective-C Quick Look bridge relies on QLPreviewPanel being
	// present in QuickLook.framework. It isn't on older systems such as
	// Intel macOS 12, where it reports ErrUnsupported. Fall back to the
	// system's qlmanage, which is the same Quick Look panel Finder uses.
	if errors.Is(err, errors.ErrUnsupported) {
		err = a.previewFallback(p)
	}
	if err != nil {
		a.err = err.Error()
	} else {
		a.err = ""
	}
	return true
}

// quickLookWithQLManage opens the system Quick Look panel in a short-lived
// helper process. It starts the command without waiting, so the UI thread is
// free while the panel is open.
func quickLookWithQLManage(path string) error {
	cmd := exec.Command("/usr/bin/qlmanage", "-p", path)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (a *app) open(p string) {
	if err := mygo.Shell.OpenPath(p); err != nil {
		a.err = err.Error()
	}
}

func (a *app) reveal(p string) {
	mygo.Shell.ShowItemInFolder(p)
}

// kindLabel renders fsearch's kind flag in the Type column. Unknown values
// are passed through so a new kind is visible instead of being called a file.
func kindLabel(kind string) string {
	switch strings.ToLower(kind) {
	case "dir", "folder":
		return "Folder"
	case "file":
		return "File"
	case "symlink", "link":
		return "Link"
	case "":
		return "—"
	default:
		return kind
	}
}

func isDirKind(kind string) bool {
	k := strings.ToLower(kind)
	return k == "dir" || k == "folder"
}

func nameRows(res NameResult) []row {
	rows := make([]row, 0, len(res.Hits))
	for i, h := range res.Hits {
		rows = append(rows, row{
			Key:  fmt.Sprintf("n%d:%s", i, h.Path),
			Path: h.Path, Dir: filepath.Dir(h.Path), Name: filepath.Base(h.Path),
			Kind: h.Kind, Size: h.Size, MTime: h.MTime,
		})
	}
	return rows
}

func grepRows(res GrepResult, limit int) []row {
	var rows []row
	for _, f := range res.Files {
		for _, m := range f.Matches {
			rows = append(rows, row{
				Key:  fmt.Sprintf("g%d:%s", len(rows), f.Path),
				Path: f.Path, Dir: filepath.Dir(f.Path), Name: filepath.Base(f.Path),
				Kind: "file", Line: m.Line, Text: m.Text,
			})
			if len(rows) >= limit {
				return rows
			}
		}
	}
	return rows
}

func main() {
	a := newApp(NewClient())
	// Keep the process alive when the window is hidden; a menu-bar app quits
	// only on Quit. On non-macOS platforms there is no menu bar to click, so
	// close there still exits.
	mygo.App.OnWindowAllClosed(func() {
		if runtime.GOOS != "darwin" {
			mygo.App.Quit()
		}
	})
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { quitting = true })
	// Re-launching the app or clicking its Dock icon should bring a hidden
	// window back instead of leaving the process running with nothing to see.
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows && a.win != nil && !a.win.IsDestroyed() {
			showWindow(a.win, a.focusSearch)
		}
	})
	mygo.App.WhenReady(func() {
		a.hide = func() { hideWindow(a.win) }
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "FSearch",
			Width:     980,
			Height:    640,
			MinWidth:  560,
			MinHeight: 360,
			StateKey:  "main",
			Content:   ui.View(a.view),
		})
		client, ok := a.searcher.(*Client)
		if ok {
			a.rescan = func(paths []string) (bool, bool, error) { return client.Rescan(paths) }
		}
		setupShell(a.win, a.focusSearch, a.handleScan)
		go a.refreshStatus()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
