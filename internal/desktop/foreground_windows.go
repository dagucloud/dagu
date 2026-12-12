// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"slices"
	"strings"

	"golang.org/x/sys/windows"
)

var (
	procSetWindowLongPtrW = user32.NewProc("SetWindowLongPtrW")
	procEnableWindow      = user32.NewProc("EnableWindow")
)

// foregroundClasses are the classes, or their beginnings, of the top-level
// windows whose controls take the foreground for their window as they
// perform a pattern: the hosts of XAML content and of Chromium.
var foregroundClasses = []string{
	"ApplicationFrameWindow", "WinUIDesktopWin32WindowClass", "Windows.UI.Core.CoreWindow",
	"Microsoft.UI.Content.DesktopChildSiteBridge", "Chrome_WidgetWin_", "CefBrowser",
}

// takesForeground reports a window of one of foregroundClasses.
func takesForeground(root windows.HWND) bool {
	name := make([]uint16, 256)
	n, err := windows.GetClassName(root, &name[0], int32(len(name))) //nolint:gosec // a fixed small length
	if err != nil || n <= 0 {
		return false
	}
	class := windows.UTF16ToString(name[:n])
	return slices.ContainsFunc(foregroundClasses, func(prefix string) bool { return strings.HasPrefix(class, prefix) })
}

// keepBehind keeps a window from coming forward while one of its elements
// performs a pattern, and returns what undoes it. The window is marked not
// to be activated, which holds back a control Windows focuses to perform
// the pattern. A control of foregroundClasses takes the foreground itself,
// which a disabled window cannot do, while the pattern still reaches the
// element: it travels to the application apart from the input a disabled
// window refuses. Other controls report themselves disabled in a disabled
// window, so theirs stays enabled. The window already in front is left as
// it is, since disabling it would cost it the foreground. It runs on the
// thread that performs the pattern, so a window that stops answering holds
// that thread and not the caller.
func keepBehind(w WindowID) (release func()) {
	root := windows.HWND(w.Handle)
	hwnd := uintptr(root)
	// A handle Windows gave to another process's window since is not the
	// window to change, nor to put back.
	owned := func() bool {
		var pid uint32
		_, err := windows.GetWindowThreadProcessId(root, &pid)
		return err == nil && pid == w.PID
	}
	if root == 0 || !owned() || windows.GetForegroundWindow() == root {
		return func() {}
	}
	var undo []func()
	exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, signedArg(gwlExStyle))
	if exStyle&wsExNoActivate == 0 {
		_, _, _ = procSetWindowLongPtrW.Call(hwnd, signedArg(gwlExStyle), exStyle|wsExNoActivate)
		undo = append(undo, func() {
			// Only the bit set here is cleared, so a style the
			// application changed meanwhile stays.
			now, _, _ := procGetWindowLongPtrW.Call(hwnd, signedArg(gwlExStyle))
			_, _, _ = procSetWindowLongPtrW.Call(hwnd, signedArg(gwlExStyle), now&^wsExNoActivate)
		})
	}
	if enabled, _, _ := procIsWindowEnabled.Call(hwnd); enabled != 0 && takesForeground(root) {
		_, _, _ = procEnableWindow.Call(hwnd, 0)
		undo = append(undo, func() { _, _, _ = procEnableWindow.Call(hwnd, 1) })
	}
	return func() {
		if !owned() {
			return
		}
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
}
