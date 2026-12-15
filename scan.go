package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// parseScanPaths reads one path per line, ignores blank lines and comments,
// and expands a leading ~. Paths are kept as typed otherwise: the daemon
// resolves them against the same file system the index was built from.
func parseScanPaths(text string) []string {
	home, _ := os.UserHomeDir()
	var paths []string
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		p := strings.TrimSpace(line)
		if p == "" || strings.HasPrefix(p, "#") {
			continue
		}
		if p == "~" || strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, p[2:])
		}
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return paths
}

type scanDialog struct {
	text   string
	submit func([]string)
	dialog *mygo.Window
}

// openScanDialog shows a small window where paths can be pasted, one per
// line. Submitting with no paths means a full rescan, same as the menu item.
func openScanDialog(submit func([]string)) {
	d := &scanDialog{submit: submit}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title:     "Rescan folders",
		Width:     520,
		Height:    360,
		MinWidth:  360,
		MinHeight: 240,
		Content:   ui.View(d.view),
	})
	d.dialog = win
	win.Show()
	win.Focus()
}

func (d *scanDialog) view(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Padding(16).Gap(10).Children(func() {
		ui.Text(c, "One folder per line. Empty means the whole disk.").TextColor(t.TextMuted)
		ui.TextArea(c, &d.text).Label("Folders to rescan").Grow(1)
		ui.Row(c).Gap(8).Children(func() {
			ui.Spacer(c)
			if ui.Button(c.Key("cancel"), "Cancel").Clicked() {
				d.dialog.Close()
			}
			if ui.Button(c.Key("scan"), "Scan").Clicked() {
				paths := parseScanPaths(d.text)
				d.dialog.Close()
				if d.submit != nil {
					d.submit(paths)
				}
			}
		})
	})
}

// handleScan dispatches a Scan menu action. The dialog callback and the
// result-directory case both funnel into app.doRescan, which owns the
// no-stacking guard.
func (a *app) handleScan(kind int) {
	switch kind {
	case scanFolders:
		openScanDialog(func(paths []string) { a.doRescan(paths) })
	case scanAll:
		a.doRescan(nil)
	case scanResults:
		a.doRescan(a.resultDirs())
	}
}
