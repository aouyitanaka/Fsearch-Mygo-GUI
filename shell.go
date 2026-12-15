package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"runtime"

	"github.com/egoist/mygo"
)

// hotkeys are tried in order at startup; the first one macOS accepts
// becomes the global shortcut for showing the window. Cmd+Shift+Space is
// the default; the rest are fallbacks for when it is already taken
// (macOS reserves it for switching input sources in some setups).
var hotkeys = []string{
	"CmdOrCtrl+Shift+Space",
	"CmdOrCtrl+Option+Space",
	"CmdOrCtrl+Shift+F",
	"CmdOrCtrl+Option+F",
}

// quitting lets the window's OnClose pass the close through to a real quit.
var quitting bool

// loginState wraps the system's open-at-login setting. setupShell uses the
// real one; tests replace the functions to avoid changing a login item.
type loginState struct {
	enabled func() bool
	set     func(bool) error
	marker  func() (string, error)
}

func systemLoginState() loginState {
	return loginState{
		enabled: mygo.App.OpenAtLogin,
		set:     mygo.App.SetOpenAtLogin,
		marker: func() (string, error) {
			dir, err := mygo.App.Path(mygo.PathUserData)
			if err != nil {
				return "", err
			}
			return filepath.Join(dir, "login-item-initialized"), nil
		},
	}
}

// loginMenuItems builds the tray menu. The checkbox shows whether the app
// currently opens at login, and clicking it changes that setting. On failure
// the check is rolled back so the menu matches the system, not the wish.
// Scan menu actions, passed in by main so the shell need not know the
// search state or the daemon client.
const (
	scanFolders = iota
	scanAll
	scanResults
)

// scanMenuItems is shared by the tray popup and the application menu bar,
// so both expose the same three rescan actions with the same IDs. Each call
// builds fresh items: MyGo attaches state and parent menus to the templates.
func scanMenuItems(onScan func(int)) []*mygo.MenuItem {
	return []*mygo.MenuItem{
		{Label: "Rescan folders…", ID: "scan-folders", Click: func(*mygo.MenuItem, *mygo.Window) { onScan(scanFolders) }},
		{Label: "Rescan everything", ID: "scan-all", Click: func(*mygo.MenuItem, *mygo.Window) { onScan(scanAll) }},
		{Label: "Rescan results", ID: "scan-results", Click: func(*mygo.MenuItem, *mygo.Window) { onScan(scanResults) }},
	}
}

// appMenuItems builds the macOS application menu: the standard File/Edit/
// View/Window menus MyGo installs by default, plus a top-level Scan menu.
// Setting a menu replaces the default one, so the roles have to be repeated.
func appMenuItems(onScan func(int)) []*mygo.MenuItem {
	return []*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Role: mygo.RoleFileMenu},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleViewMenu},
		{Label: "Scan", ID: "scan-menu", Submenu: scanMenuItems(onScan)},
		{Role: mygo.RoleWindowMenu},
	}
}

func loginMenuItems(s loginState, win *mygo.Window, onShow func(), onScan func(int)) []*mygo.MenuItem {
	return []*mygo.MenuItem{
		{Label: "Show FSearch", Click: func(*mygo.MenuItem, *mygo.Window) { showWindow(win, onShow) }},
		mygo.Separator(),
		{
			Label: "Open at Login", Type: mygo.MenuItemCheckbox, ID: "login",
			Checked: s.enabled(),
			Click: func(it *mygo.MenuItem, _ *mygo.Window) {
				if err := s.set(it.IsChecked()); err != nil {
					log.Printf("open at login: %v", err)
					it.SetChecked(!it.IsChecked())
				}
			},
		},
		mygo.Separator(),
		{Label: "Scan", Submenu: scanMenuItems(onScan)},
		mygo.Separator(),
		{Role: mygo.RoleQuit},
	}
}

// enableDefaultLoginItem turns on open-at-login on the first run only. The
// marker keeps a later choice in the menu from being overwritten on restart.
// `mygo dev` has no app bundle and cannot register, so it leaves the marker
// absent and tries again from a real build.
func enableDefaultLoginItem(s loginState) {
	path, err := s.marker()
	if err != nil {
		log.Printf("open at login: %v", err)
		return
	}
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := s.set(true); err != nil {
		log.Printf("open at login: %v", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("open at login: %v", err)
		return
	}
	if err := os.WriteFile(path, []byte("1"), 0o644); err != nil {
		log.Printf("open at login: %v", err)
	}
}

// setupShell turns the app into a menu-bar resident with a global hotkey:
//   - a template icon in the macOS menu bar (left click toggles the window,
//     right click opens a menu with Show, Open at Login and Quit);
//   - a global shortcut that shows the window and focuses its search field
//     from anywhere, with the current query selected for quick replacement;
//   - closing the window hides it and its Dock icon instead of quitting, so
//     fsearch's status and the search state survive; the Dock icon returns
//     when the window shows again, and only Quit (menu or Cmd+Q) exits.
func setupShell(win *mygo.Window, onShow func(), onScan func(int)) {
	// The application menu bar (File / Edit / View / Window) is separate from
	// the tray popup; install our own copy with Scan beside those menus.
	if runtime.GOOS == "darwin" {
		mygo.App.SetMenu(mygo.NewMenu(appMenuItems(onScan)))
	}
	s := systemLoginState()
	enableDefaultLoginItem(s)
	tray, err := mygo.NewTray(mygo.TrayOptions{
		Icon:           trayIcon(),
		IconIsTemplate: true,
		ToolTip:        "FSearch — click to show",
	})
	if err != nil {
		log.Printf("menu bar icon: %v", err)
	} else {
		tray.OnClick(func() { toggleWindow(win, onShow) })
		menu := mygo.NewMenu(loginMenuItems(s, win, onShow, onScan))
		// On macOS a TrayOptions.Menu would swallow the primary click, so
		// install it only for the right-click popup, then remove it.
		if runtime.GOOS == "darwin" {
			tray.OnRightClick(func() {
				tray.SetMenu(menu)
				defer tray.SetMenu(nil)
				tray.PopUpMenu()
			})
		} else {
			tray.SetMenu(menu)
		}
	}

	win.OnClose(func(e *mygo.CloseEvent) {
		if quitting {
			return
		}
		e.PreventDefault()
		hideWindow(win)
	})

	for _, acc := range hotkeys {
		key := acc
		if err := mygo.GlobalShortcut.Register(key, func() { showWindow(win, onShow) }); err != nil {
			log.Printf("global shortcut %s unavailable: %v", key, err)
			continue
		}
		log.Printf("global shortcut: %s", key)
		break
	}
}

func showWindow(win *mygo.Window, onShow func()) {
	// accessory mode (a hidden Dock icon) can still show windows, but going
	// back to the regular policy first keeps the window active and in the
	// app switcher while it is on screen.
	if runtime.GOOS == "darwin" {
		mygo.App.Dock.Show()
	}
	win.Show()
	win.Focus()
	if onShow != nil {
		onShow()
	}
}

// hideWindow keeps the daemon and search state alive but takes the window and
// its Dock icon off screen; the menu-bar icon and global shortcut bring it back.
func hideWindow(win *mygo.Window) {
	win.Hide()
	if runtime.GOOS == "darwin" {
		mygo.App.Dock.Hide()
	}
}

func toggleWindow(win *mygo.Window, onShow func()) {
	if win.IsVisible() {
		hideWindow(win)
	} else {
		showWindow(win, onShow)
	}
}

// trayIcon draws a magnifying glass, black on transparent so macOS tints
// it for the current menu bar appearance (template icon).
func trayIcon() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	ink := color.NRGBA{R: 79, G: 124, B: 255, A: 255}
	if runtime.GOOS == "darwin" {
		ink = color.NRGBA{A: 255}
	}
	fill := func(r image.Rectangle) {
		draw.Draw(img, r, image.NewUniform(ink), image.Point{}, draw.Src)
	}
	// Ring: four bars approximate a circle at 32px, plus a handle.
	fill(image.Rect(7, 5, 19, 7))   // top
	fill(image.Rect(7, 17, 19, 19)) // bottom
	fill(image.Rect(5, 7, 7, 17))   // left
	fill(image.Rect(17, 7, 19, 17)) // right
	fill(image.Rect(18, 17, 21, 19))
	fill(image.Rect(20, 19, 23, 21))
	fill(image.Rect(22, 21, 25, 24))
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
