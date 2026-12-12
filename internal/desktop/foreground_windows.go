// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"golang.org/x/sys/windows"
)

var (
	procSetWindowLongPtrW = user32.NewProc("SetWindowLongPtrW")
	procEnableWindow      = user32.NewProc("EnableWindow")
)

// keepBehind keeps a window from coming forward while one of its elements
// performs a pattern, and returns what undoes it. A control's handler may
// take the foreground for its window as it runs, which a window that is
// disabled and not to be activated cannot do, while the pattern still
// reaches the element: it travels to the application apart from the input
// a disabled window refuses. The window already in front is left as it is,
// since disabling it would cost it the foreground.
func keepBehind(root windows.HWND) (release func()) {
	hwnd := uintptr(root)
	if root == 0 || windows.GetForegroundWindow() == root {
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
	if enabled, _, _ := procIsWindowEnabled.Call(hwnd); enabled != 0 {
		_, _, _ = procEnableWindow.Call(hwnd, 0)
		undo = append(undo, func() { _, _, _ = procEnableWindow.Call(hwnd, 1) })
	}
	return func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
}
