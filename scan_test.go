package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestParseScanPaths(t *testing.T) {
	home, _ := os.UserHomeDir()
	text := "  /a/one  \n\n# comment\n~/two\n/a/one\n ~/three \n"
	paths := parseScanPaths(text)
	want := []string{"/a/one", filepath.Join(home, "two"), filepath.Join(home, "three")}
	if len(paths) != len(want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Errorf("paths[%d] = %q, want %q", i, paths[i], want[i])
		}
	}
}

func TestResultDirsDeduplicates(t *testing.T) {
	a := newApp(&fake{})
	a.rows = []row{
		{Key: "1", Path: "/a/one.txt", Dir: "/a", Kind: "file"},
		{Key: "2", Path: "/a/two.txt", Dir: "/a", Kind: "file"},
		{Key: "3", Path: "/b/sub", Dir: "/b", Kind: "dir"},
		{Key: "4", Path: "/c/three.txt", Dir: "/c", Kind: "file"},
	}
	a.resort()
	got := a.resultDirs()
	want := []string{"/a", "/b/sub", "/c"}
	if len(got) != len(want) {
		t.Fatalf("dirs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("dirs[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestScanMenuHasThreeItems(t *testing.T) {
	items := loginMenuItems(testLoginState(t.TempDir(), true, nil, &[]bool{}), nil, nil, nil)
	var scan *mygo.MenuItem
	for _, it := range items {
		if it.ID == "" && it.Label == "Scan" {
			scan = it
		}
	}
	if scan == nil || len(scan.Submenu) != 3 {
		t.Fatalf("no Scan submenu with 3 items: %+v", scan)
	}
	for i, want := range []string{"Rescan folders…", "Rescan everything", "Rescan results"} {
		if scan.Submenu[i].Label != want {
			t.Errorf("item %d = %q, want %q", i, scan.Submenu[i].Label, want)
		}
	}
}

// The main menu bar is a different menu from the tray popup: Scan has to be
// a top-level entry alongside the standard macOS menus, with the same three
// actions wired to the same dispatcher.
func TestAppMenuHasScanEntry(t *testing.T) {
	var got []int
	items := appMenuItems(func(kind int) { got = append(got, kind) })
	wantRoles := []mygo.MenuRole{
		mygo.RoleAppMenu, mygo.RoleFileMenu, mygo.RoleEditMenu,
		mygo.RoleViewMenu, "", mygo.RoleWindowMenu,
	}
	if len(items) != len(wantRoles) {
		t.Fatalf("app menu items = %d, want %d", len(items), len(wantRoles))
	}
	for i, role := range wantRoles {
		if items[i].Role != role {
			t.Errorf("item %d role = %q, want %q", i, items[i].Role, role)
		}
	}
	scan := items[4]
	if scan.Label != "Scan" || scan.ID != "scan-menu" || len(scan.Submenu) != 3 {
		t.Fatalf("top-level Scan menu = %+v", scan)
	}
	for _, it := range scan.Submenu {
		it.Click(it, nil)
	}
	want := []int{scanFolders, scanAll, scanResults}
	if len(got) != len(want) {
		t.Fatalf("clicks = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("click %d = %d, want %d", i, got[i], want[i])
		}
	}
	// MyGo expands menu roles when the template becomes a native menu; Scan
	// must survive that step with its three actions intact.
	menu := mygo.NewMenu(appMenuItems(func(int) {}))
	built := menu.Items()[4]
	if built.Label != "Scan" || len(built.Submenu) != 3 {
		t.Errorf("built Scan menu = %+v", built)
	}
}

func TestDoRescanNoStacking(t *testing.T) {
	a := newApp(&fake{})
	calls := make(chan []string, 4)
	release := make(chan struct{})
	a.rescan = func(paths []string) (bool, bool, error) {
		calls <- paths
		// Hold the call so the second request sees the local latch.
		<-release
		return true, false, nil
	}
	a.doRescan([]string{"/a"})
	tt := ui.NewTester(a.view, 640, 400)
	tt.Frame()
	select {
	case paths := <-calls:
		if len(paths) != 1 || paths[0] != "/a" {
			t.Errorf("rescan paths = %v", paths)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rescan was not called")
	}
	a.doRescan([]string{"/b"})
	select {
	case paths := <-calls:
		t.Fatalf("second rescan stacked: %v", paths)
	case <-time.After(50 * time.Millisecond):
	}
	if !a.rescanning {
		t.Fatal("rescanning flag not set while a scan is in flight")
	}
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " "), "already running") {
		t.Errorf("no busy notice in %q", tt.Texts())
	}
	close(release)
	waitFor(t, tt, func() bool { return !a.rescanning })
}
