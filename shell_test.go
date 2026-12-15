package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
)

func testLoginState(dir string, on bool, setErr error, calls *[]bool) loginState {
	return loginState{
		enabled: func() bool { return on },
		set: func(v bool) error {
			*calls = append(*calls, v)
			return setErr
		},
		marker: func() (string, error) { return filepath.Join(dir, "login-item-initialized"), nil },
	}
}

func findLoginItem(items []*mygo.MenuItem) *mygo.MenuItem {
	for _, it := range items {
		if it.ID == "login" {
			return it
		}
	}
	return nil
}

func TestLoginMenuItemChecked(t *testing.T) {
	for _, on := range []bool{true, false} {
		items := loginMenuItems(testLoginState(t.TempDir(), on, nil, &[]bool{}), nil, nil, nil)
		it := findLoginItem(items)
		if it == nil {
			t.Fatal("no Open at Login item in the menu")
		}
		if it.Label != "Open at Login" || it.Type != mygo.MenuItemCheckbox || it.Checked != on {
			t.Errorf("item = %+v, want checkbox checked=%v", it, on)
		}
	}
}

// MyGo toggles a checkbox before calling Click, so the handler must pass
// that new state to the system rather than the old one.
func TestLoginMenuItemClickSetsNewState(t *testing.T) {
	var calls []bool
	s := testLoginState(t.TempDir(), true, nil, &calls)
	it := findLoginItem(loginMenuItems(s, nil, nil, nil))
	it.SetChecked(false)
	it.Click(it, nil)
	if len(calls) != 1 || calls[0] != false {
		t.Errorf("SetOpenAtLogin calls = %v, want [false]", calls)
	}
}

func TestLoginMenuItemRollsBackOnFailure(t *testing.T) {
	var calls []bool
	s := testLoginState(t.TempDir(), true, errors.New("denied"), &calls)
	it := findLoginItem(loginMenuItems(s, nil, nil, nil))
	it.SetChecked(false)
	it.Click(it, nil)
	if !it.IsChecked() {
		t.Error("check mark did not roll back after a failed change")
	}
}

func TestEnableDefaultLoginItemOnce(t *testing.T) {
	dir := t.TempDir()
	var calls []bool
	s := testLoginState(dir, false, nil, &calls)
	enableDefaultLoginItem(s)
	enableDefaultLoginItem(s)
	if len(calls) != 1 || !calls[0] {
		t.Errorf("SetOpenAtLogin calls = %v, want one true", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "login-item-initialized")); err != nil {
		t.Errorf("no marker written: %v", err)
	}
}

// A failed registration leaves no marker, so a later real build can retry.
func TestEnableDefaultLoginItemRetriesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	var calls []bool
	s := testLoginState(dir, false, errors.New("no app bundle"), &calls)
	enableDefaultLoginItem(s)
	if _, err := os.Stat(filepath.Join(dir, "login-item-initialized")); !os.IsNotExist(err) {
		t.Errorf("marker written after failure: %v", err)
	}
	s.set = func(v bool) error { calls = append(calls, v); return nil }
	enableDefaultLoginItem(s)
	if len(calls) != 2 || !calls[1] {
		t.Errorf("SetOpenAtLogin calls = %v, want [false true]", calls)
	}
}
