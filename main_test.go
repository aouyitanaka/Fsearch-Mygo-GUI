package main

import (
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// fake stands in for the fsearch daemon.
type fake struct {
	hits     []Hit
	files    []GrepFile
	err      error
	searches atomic.Int32
	lastQ    atomic.Value
}

func (f *fake) Search(q string, limit int) (NameResult, error) {
	f.searches.Add(1)
	f.lastQ.Store(q)
	return NameResult{Hits: f.hits, TookUS: 120}, f.err
}

func (f *fake) Grep(q string, limit int) (GrepResult, error) {
	f.searches.Add(1)
	f.lastQ.Store(q)
	return GrepResult{Files: f.files, Complete: true}, f.err
}

func (f *fake) Status() (Status, error) { return Status{Entries: 8_300_000}, nil }

func sampleHits() []Hit {
	return []Hit{
		{Kind: "file", Path: "/Users/ada/Developer/fsearch/src/main.rs", Size: 4096, MTime: 1_760_000_000},
		{Kind: "file", Path: "/Users/ada/Developer/other/main.go", Size: 100, MTime: 1_750_000_000},
		{Kind: "dir", Path: "/Users/ada/Documents/main", MTime: 1_740_000_000},
	}
}

// settle runs the debounce and the search to the end.
func settle(t *testing.T, tt *ui.Tester, a *app) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		tt.Frame()
		if a.idle() {
			return
		}
	}
	t.Fatal("search did not finish")
}

func TestSearchByName(t *testing.T) {
	f := &fake{hits: sampleHits()}
	a := newApp(f)
	tt := ui.NewTester(a.view, 980, 640)

	if !tt.HasText("Search every file on this Mac") {
		t.Fatalf("no hint on an empty query: %q", tt.Texts())
	}
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Type("main")
	settle(t, tt, a)

	if got := f.lastQ.Load(); got != "main" {
		t.Errorf("searched %v, want main", got)
	}
	for _, want := range []string{"main.rs", "main.go", "3 files", "4.0 KB"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q in %q", want, tt.Texts())
		}
	}
}

// The empty window is the only cheat sheet many users see, so keep the
// README's query examples and rules here as well.
func TestHintCoversFsearchSyntax(t *testing.T) {
	a := newApp(&fake{})
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	for _, want := range []string{
		"fsearch 'readme in:~/Developer'",
		"type:image size:>5mb mtime:<7d",
		"ext:rs regex:fn\\s+\\w+_dir",
		"sym:apply_dir",
		"src/**/*.{c,h} !test/ init",
		"git:modified in:~/Developer/app",
		"mian.rs",
		"Content mode is smart-case",
		"removes its Dock icon",
		"select the query, press again to clear and restore relevance",
		"jump into the results and move the highlight",
		"copy the name/path of every chosen row",
	} {
		if !tt.HasText(want) {
			t.Errorf("missing %q in hint: %q", want, tt.Texts())
		}
	}
}

func TestTypingSearchesOnce(t *testing.T) {
	f := &fake{hits: sampleHits()}
	a := newApp(f)
	tt := ui.NewTester(a.view, 980, 640)
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	for _, ch := range "main" {
		tt.Type(string(ch))
	}
	settle(t, tt, a)
	if n := f.searches.Load(); n != 1 {
		t.Errorf("%d searches for one burst of typing, want 1", n)
	}
}

func TestStaleAnswerIsDropped(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.startSearch()
	a.clear() // the user emptied the box before the answer came
	time.Sleep(100 * time.Millisecond)
	a.drain()
	if len(a.rows) != 0 {
		t.Errorf("a stale answer filled %d rows", len(a.rows))
	}
}

func TestContentMode(t *testing.T) {
	f := &fake{files: []GrepFile{{
		Path:    "/Users/ada/Developer/fsearch/src/server.rs",
		Matches: []GrepMatch{{Line: 162, Text: "    let op = v.get(\"op\")"}},
	}}}
	a := newApp(f)
	a.mode = modeContent
	tt := ui.NewTester(a.view, 980, 640)
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Type("ext:rs op")
	settle(t, tt, a)
	for _, want := range []string{"server.rs", "162", "1 matches"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q in %q", want, tt.Texts())
		}
	}
}

// Several matches in one file make several rows with the same path. MyGo
// requires distinct element keys, so the table cannot key rows by path.
func TestContentModeDuplicatePaths(t *testing.T) {
	f := &fake{files: []GrepFile{{
		Path: "/Users/ada/a.go",
		Matches: []GrepMatch{
			{Line: 1, Text: "first"},
			{Line: 2, Text: "second"},
		},
	}}}
	a := newApp(f)
	a.mode = modeContent
	tt := ui.NewTester(a.view, 980, 640)
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Type("first")
	settle(t, tt, a)
	if len(a.sorted) != 2 {
		t.Fatalf("%d rows for two matches in one file, want 2", len(a.sorted))
	}
}

// Secondary columns must switch to AccentText on a highlighted row: writing
// a fixed TextMuted there leaves dark text on MyGo's blue selected row.
func TestMutedColorOnSelectedRow(t *testing.T) {
	a := newApp(&fake{})
	a.sorted = []row{{Key: "a", Path: "/a"}, {Key: "b", Path: "/b"}}
	a.chosen.Add("b")

	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	tm := ui.LightTheme()
	wantMuted, wantAccent := tm.TextMuted, tm.AccentText
	if got := a.mutedColor(tm, "a"); got != wantMuted {
		t.Errorf("unselected row color = %v, want %v", got, wantMuted)
	}
	if got := a.mutedColor(tm, "b"); got != wantAccent {
		t.Errorf("selected row color = %v, want %v", got, wantAccent)
	}
}

func TestIndexingNotice(t *testing.T) {
	f := &fake{err: &IndexingError{Message: "indexing: 2.1M entries so far"}}
	a := newApp(f)
	tt := ui.NewTester(a.view, 980, 640)
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Type("main")
	settle(t, tt, a)
	if !tt.HasText("indexing: 2.1M entries so far") {
		t.Errorf("texts %q", tt.Texts())
	}
}

func TestError(t *testing.T) {
	a := newApp(&fake{err: errors.New("bad query")})
	tt := ui.NewTester(a.view, 980, 640)
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Type("main")
	settle(t, tt, a)
	if !tt.HasText("bad query") {
		t.Errorf("texts %q", tt.Texts())
	}
}

func TestSort(t *testing.T) {
	a := newApp(&fake{})
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.sort = ui.SortOrder{Column: "size"}
	a.resort()
	if a.sorted[0].Size != 0 || a.sorted[2].Size != 4096 {
		t.Errorf("ascending by size: %+v", a.sorted)
	}
	a.sort.Descending = true
	a.resort()
	if a.sorted[0].Size != 4096 {
		t.Errorf("descending by size: %+v", a.sorted)
	}
}

// MyGo's header click only toggles ascending/descending; Relevance is how the
// user gets back to the ranking fsearch returned.
func TestRelevanceRestoresSearchOrder(t *testing.T) {
	a := newApp(&fake{})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.sort = ui.SortOrder{Column: "name"}
	a.resort()

	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	if err := tt.Click("Relevance"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	if a.sort != (ui.SortOrder{}) {
		t.Errorf("sort after Relevance = %+v, want none", a.sort)
	}
	if len(a.sorted) != len(a.rows) {
		t.Fatalf("%d rows after Relevance, want %d", len(a.sorted), len(a.rows))
	}
	for i := range a.rows {
		if a.sorted[i].Key != a.rows[i].Key {
			t.Fatalf("row %d after Relevance = %s, want %s", i, a.sorted[i].Key, a.rows[i].Key)
		}
	}
}

func TestRelevanceTooltipExplainsReset(t *testing.T) {
	a := newApp(&fake{})
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.sort = ui.SortOrder{Column: "name"}
	a.resort()

	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	r, ok := tt.Find("Relevance")
	if !ok {
		t.Fatal("Relevance button not found")
	}
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(700 * time.Millisecond)
	if !tt.HasText("Reset sort: back to fsearch's relevance order") {
		t.Fatalf("Relevance tooltip missing; texts: %q", tt.Texts())
	}
}

func TestSpaceQuickLooksSelectedResult(t *testing.T) {
	a := newApp(&fake{})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	a.selected = 0
	var previews []string
	a.preview = func(p string) error {
		previews = append(previews, p)
		return nil
	}

	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	if err := tt.Click("main.rs"); err != nil {
		t.Fatalf("%v; texts: %q", err, tt.Texts())
	}
	tt.Frame()
	if _, ok := a.path(a.selected); !ok {
		t.Fatal("click did not select a row")
	}

	tt.Key(0, ui.KeyDown)
	if len(previews) != 0 {
		t.Fatalf("arrow key previewed %q", previews)
	}
	want, ok := a.path(a.selected)
	if !ok {
		t.Fatal("arrow key lost the selection")
	}
	tt.Key(0, ui.KeySpace)
	if len(previews) != 1 || previews[0] != want {
		t.Fatalf("Space previewed %q, want [%s]", previews, want)
	}

	// The search field keeps its space: the results handler is not in its
	// focus chain.
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Key(0, ui.KeySpace)
	if len(previews) != 1 {
		t.Fatalf("space in the search field previewed %q", previews[1:])
	}
}

func TestQuickLookFallsBackOnUnsupported(t *testing.T) {
	a := newApp(&fake{})
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	a.selected = 0
	want, ok := a.path(a.selected)
	if !ok {
		t.Fatal("no selected row")
	}

	var fallback []string
	a.preview = func(string) error { return errors.ErrUnsupported }
	a.previewFallback = func(p string) error {
		fallback = append(fallback, p)
		return nil
	}
	if !a.quickLook() {
		t.Fatal("quickLook did not handle the selected row")
	}
	if len(fallback) != 1 || fallback[0] != want {
		t.Fatalf("unsupported preview fell back to %q, want [%s]", fallback, want)
	}
	if a.err != "" {
		t.Fatalf("unexpected error after fallback: %s", a.err)
	}

	// A real failure is not a platform mismatch: don't show two previews.
	boom := errors.New("boom")
	a.preview = func(string) error { return boom }
	a.quickLook()
	if len(fallback) != 1 {
		t.Fatalf("ordinary error also fell back: %q", fallback)
	}
	if a.err != boom.Error() {
		t.Fatalf("error = %q, want %q", a.err, boom)
	}
}

// Escape steps back one stage at a time: first select the query, then clear
// it and restore relevance, then hide the window.
func TestEscapeSelectsClearsThenHides(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.sort = ui.SortOrder{Column: "name"}
	a.resort()
	hidden := 0
	a.hide = func() { hidden++ }

	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()

	// First Escape selects the query: no clearing, no sort reset, no hide.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.query != "main" {
		t.Errorf("query after first Escape = %q, want main", a.query)
	}
	if a.sort.Column != "name" {
		t.Errorf("sort after first Escape = %+v, want name", a.sort)
	}
	if hidden != 0 {
		t.Fatalf("first Escape hid the window (%d times)", hidden)
	}
	if !a.escArmed {
		t.Fatal("first Escape did not arm the clear stage")
	}

	// Second Escape clears the query and restores fsearch's ranking.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.query != "" {
		t.Errorf("query after second Escape = %q, want empty", a.query)
	}
	if a.sort != (ui.SortOrder{}) {
		t.Errorf("sort after second Escape = %+v, want none", a.sort)
	}
	if len(a.sorted) != 0 {
		t.Errorf("rows after second Escape = %d, want 0", len(a.sorted))
	}
	if hidden != 0 {
		t.Fatalf("second Escape hid the window (%d times)", hidden)
	}

	// Third Escape hides to the menu bar.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if hidden != 1 {
		t.Fatalf("third Escape hid the window %d times, want 1", hidden)
	}
}

func TestEscapeWithEmptyQueryHidesAndResetsSort(t *testing.T) {
	a := newApp(&fake{})
	a.sort = ui.SortOrder{Column: "size"}
	hidden := 0
	a.hide = func() { hidden++ }
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if hidden != 1 {
		t.Fatalf("Escape hid the window %d times, want 1", hidden)
	}
	if a.sort != (ui.SortOrder{}) {
		t.Errorf("sort after Escape = %+v, want none", a.sort)
	}
}

// Down/Up in the search box jumps into the results, selecting the first row
// and moving the keyboard focus to the table.
func TestArrowFromSearchFocusesResults(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.Focused("Search files") {
		t.Fatal("search field was not focused")
	}

	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if a.selected != 0 {
		t.Fatalf("selected after Down = %d, want 0", a.selected)
	}
	if !a.chosen.Has(a.sorted[0].Key) {
		t.Fatal("first row was not highlighted")
	}
	if !tt.Focused("Results") {
		t.Fatal("results table did not get the focus")
	}

	// With the table focused, its own handling continues the navigation.
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if a.selected != 1 {
		t.Fatalf("selected after second Down = %d, want 1", a.selected)
	}
}

// The first Escape selects the whole query, so typing replaces it rather
// than appending. This is the point of the extra "select" stage.
func TestEscapeFirstStageSelectsForOverwrite(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !tt.Focused("Search files") {
		t.Fatal("search field did not keep focus after Escape")
	}
	tt.Type("x")
	tt.Frame()
	if a.query != "x" {
		t.Fatalf("typing after first Escape = %q, want x (query replaced)", a.query)
	}
}

// Activation selects the query for typing over, but Escape still starts at
// the select stage: one Esc selects, the next clears.
func TestActivationThenEscapeStages(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	a.focusSearch()
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.query != "main" {
		t.Fatalf("query after first Escape = %q, want main", a.query)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.query != "" {
		t.Fatalf("query after second Escape = %q, want empty", a.query)
	}
}

// Showing the window focuses the field and selects the text: the next
// keystroke replaces the query instead of appending to it.
func TestFocusSearchSelectsQuery(t *testing.T) {
	a := newApp(&fake{})
	a.query = "main"
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	a.focusSearch()
	tt.Frame()
	if !tt.Focused("Search files") {
		t.Fatal("search field did not get the focus")
	}
	tt.Type("x")
	tt.Frame()
	if a.query != "x" {
		t.Fatalf("typing after focus = %q, want x", a.query)
	}
}

func TestSplitGrep(t *testing.T) {
	p, f := splitGrep("ext:rs in:~/Developer apply_dir")
	if p != "apply_dir" || f != "ext:rs in:~/Developer" {
		t.Errorf("got %q, %q", p, f)
	}
	p, f = splitGrep("a:b plain")
	if p != "a:b plain" || f != "" {
		t.Errorf("unknown key kept as text: %q, %q", p, f)
	}
}

func TestFormat(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 5 << 20: "5.0 MB"} {
		if got := formatSize(in); got != want {
			t.Errorf("formatSize(%d) = %q, want %q", in, got, want)
		}
	}
	if got := formatCount(8_300_000); !strings.HasPrefix(got, "8.3") {
		t.Errorf("formatCount = %q", got)
	}
}

func TestKindLabel(t *testing.T) {
	for in, want := range map[string]string{
		"dir": "Folder", "folder": "Folder", "DIR": "Folder",
		"file": "File", "FILE": "File",
		"symlink": "Link", "link": "Link",
		"": "—", "weird": "weird",
	} {
		if got := kindLabel(in); got != want {
			t.Errorf("kindLabel(%q) = %q, want %q", in, got, want)
		}
	}
	if !isDirKind("dir") || !isDirKind("folder") || isDirKind("file") {
		t.Error("isDirKind misclassified a kind")
	}
}

// fsearch already tells us whether a hit is a folder; that has to be visible
// in the list, not just hidden in the Size column.
func TestResultTypeColumn(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	for _, want := range []string{"Type", "Folder", "File"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q in %q", want, tt.Texts())
		}
	}
	if a.sorted[2].Kind != "dir" {
		t.Errorf("nameRows lost the kind: %+v", a.sorted[2])
	}
}

func TestResultMenuCopiesNamesAndPathsForMultiSelect(t *testing.T) {
	a := newApp(&fake{hits: sampleHits()})
	a.query = "main"
	a.rows = nameRows(NameResult{Hits: sampleHits()})
	a.resort()
	var copied string
	a.copyText = func(s string) { copied = s }
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()

	// Choose the first and third rows, then right-click one of them: a
	// right-click on an already chosen row keeps the whole selection.
	a.chosen.Add(a.sorted[0].Key)
	a.chosen.Add(a.sorted[2].Key)
	tt.Frame()
	if err := tt.RightClick("main.rs"); err != nil {
		t.Fatal(err)
	}
	menu := strings.Join(tt.Menu(), " ")
	for _, want := range []string{"Delete", "Copy Name", "Copy Path"} {
		if !strings.Contains(menu, want) {
			t.Errorf("menu %q has no %q", menu, want)
		}
	}

	if err := tt.ChooseMenuItem("Copy Name"); err != nil {
		t.Fatal(err)
	}
	if want := "main.rs\nmain"; copied != want {
		t.Errorf("Copy Name = %q, want %q", copied, want)
	}

	if err := tt.RightClick("main.rs"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Copy Path"); err != nil {
		t.Fatal(err)
	}
	want := "/Users/ada/Developer/fsearch/src/main.rs\n/Users/ada/Documents/main"
	if copied != want {
		t.Errorf("Copy Path = %q, want %q", copied, want)
	}
}

// waitFor keeps the headless frame pumping while a menu action works on a
// goroutine, so queued apply() changes are visible to the assertions.
func waitFor(t *testing.T, tt *ui.Tester, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met")
}

func TestDeleteAsksBeforeTrashing(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "one.txt")
	second := filepath.Join(dir, "two.txt")
	if err := os.WriteFile(first, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	hits := []Hit{{Kind: "file", Path: first}, {Kind: "file", Path: second}}
	a := newApp(&fake{hits: hits})
	a.query = "txt"
	a.rows = nameRows(NameResult{Hits: hits})
	a.resort()
	a.chosen.Add(a.sorted[0].Key)
	a.chosen.Add(a.sorted[1].Key)

	asked := make(chan mygo.MessageOptions, 1)
	answer := make(chan int, 1)
	a.confirm = func(o mygo.MessageOptions) (mygo.MessageResult, error) {
		asked <- o
		return mygo.MessageResult{Button: <-answer}, nil
	}
	trashed := make(chan []string, 1)
	a.trash = func(paths []string) error {
		trashed <- paths
		for _, p := range paths {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
		return nil
	}
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()

	if err := tt.RightClick("one.txt"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Delete"); err != nil {
		t.Fatal(err)
	}
	opts := <-asked
	if opts.Type != mygo.MessageWarning || len(opts.Buttons) != 2 || opts.CancelButton != 0 {
		t.Errorf("bad confirmation dialog: %+v", opts)
	}
	if !strings.Contains(opts.Detail, "one.txt") || !strings.Contains(opts.Detail, "two.txt") {
		t.Errorf("confirmation detail misses names: %q", opts.Detail)
	}
	answer <- 0 // Cancel.
	select {
	case paths := <-trashed:
		t.Fatalf("trashed without confirmation: %v", paths)
	case <-time.After(100 * time.Millisecond):
	}
	for _, p := range []string{first, second} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("cancel removed %s: %v", p, err)
		}
	}

	if err := tt.RightClick("one.txt"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Delete"); err != nil {
		t.Fatal(err)
	}
	<-asked
	answer <- 1 // Move to Trash.
	select {
	case paths := <-trashed:
		if len(paths) != 2 {
			t.Errorf("trashed %d paths, want 2", len(paths))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("trash was not called")
	}
	waitFor(t, tt, func() bool { return len(a.rows) == 0 })
	if !tt.HasText("Moved 2 item(s) to the Trash") {
		t.Errorf("no success notice in %q", tt.Texts())
	}
}

func TestDeleteReportsFailure(t *testing.T) {
	p := filepath.Join(t.TempDir(), "locked.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newApp(&fake{hits: []Hit{{Kind: "file", Path: p}}})
	a.query = "locked"
	a.rows = nameRows(NameResult{Hits: []Hit{{Kind: "file", Path: p}}})
	a.resort()
	a.chosen.Add(a.sorted[0].Key)
	a.confirm = func(mygo.MessageOptions) (mygo.MessageResult, error) {
		return mygo.MessageResult{Button: 1}, nil
	}
	a.trash = func([]string) error { return errors.New("permission denied") }
	tt := ui.NewTester(a.view, 980, 640)
	tt.Frame()
	if err := tt.RightClick("locked.txt"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Delete"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return strings.Contains(strings.Join(tt.Texts(), " "), "permission denied") })
	if len(a.rows) != 1 {
		t.Errorf("failed delete dropped the row: %d left", len(a.rows))
	}
}

func TestAppleScriptString(t *testing.T) {
	in := `/tmp/a "b"\c` + "\n" + "d\te"
	want := `"/tmp/a \"b\"\\c" & (ASCII character 10) & "d" & (ASCII character 9) & "e"`
	if got := appleScriptString(in); got != want {
		t.Errorf("appleScriptString(%q) = %q, want %q", in, got, want)
	}
}

// TestSnapshot writes what the window shows to SNAPSHOT_DIR, to look at.
func TestSnapshot(t *testing.T) {
	dir := os.Getenv("SNAPSHOT_DIR")
	if dir == "" {
		t.Skip("SNAPSHOT_DIR not set")
	}
	a := newApp(&fake{hits: sampleHits()})
	tt := ui.NewTester(a.view, 980, 640)
	save := func(name string) {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	tt.Frame()
	save("empty.png")
	if err := tt.Click("Search files"); err != nil {
		t.Fatal(err)
	}
	tt.Type("main")
	settle(t, tt, a)
	save("results.png")
}
