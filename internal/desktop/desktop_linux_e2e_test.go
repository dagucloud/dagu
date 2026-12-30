// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package desktop

import (
	"image"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The windows the tests operate, one for each toolkit. Each has the fields
// "Order no." and "Customer", a "Delivery" choice, a "Gift wrap" checkbox,
// and an "Add order" button that writes what they hold to standard output.
var linuxForms = map[string]string{
	"GTK 3": `
import gi; gi.require_version("Gtk", "3.0")
from gi.repository import Gtk
w = Gtk.Window(title="Orders"); g = Gtk.Grid(row_spacing=8, margin=12); w.add(g)
fields = []
for i, name in enumerate(["Order no.", "Customer"]):
    label, entry = Gtk.Label(label=name), Gtk.Entry(); label.set_mnemonic_widget(entry)
    g.attach(label, 0, i, 1, 1); g.attach(entry, 1, i, 1, 1); fields.append(entry)
label, combo = Gtk.Label(label="Delivery"), Gtk.ComboBoxText(); label.set_mnemonic_widget(combo)
[combo.append_text(o) for o in ("standard", "express")]; combo.set_active(0)
g.attach(label, 0, 2, 1, 1); g.attach(combo, 1, 2, 1, 1)
check = Gtk.CheckButton(label="Gift wrap"); g.attach(check, 1, 3, 1, 1)
button = Gtk.Button(label="Add order"); g.attach(button, 1, 4, 1, 1)
button.connect("clicked", lambda _: print("|".join([f.get_text() for f in fields] + [combo.get_active_text(), str(check.get_active())]), flush=True))
w.show_all(); Gtk.main()
`,
	"GTK 4": `
import gi; gi.require_version("Gtk", "4.0")
from gi.repository import Gtk
def start(app):
    w = Gtk.ApplicationWindow(application=app, title="Orders"); g = Gtk.Grid(row_spacing=8); w.set_child(g)
    w.set_titlebar(Gtk.HeaderBar())
    fields = []
    for i, name in enumerate(["Order no.", "Customer"]):
        label, entry = Gtk.Label(label=name), Gtk.Entry(); label.set_mnemonic_widget(entry)
        g.attach(label, 0, i, 1, 1); g.attach(entry, 1, i, 1, 1); fields.append(entry)
    label, combo = Gtk.Label(label="Delivery"), Gtk.DropDown.new_from_strings(["standard", "express"]); label.set_mnemonic_widget(combo)
    g.attach(label, 0, 2, 1, 1); g.attach(combo, 1, 2, 1, 1)
    check = Gtk.CheckButton(label="Gift wrap"); g.attach(check, 1, 3, 1, 1)
    button = Gtk.Button(label="Add order"); g.attach(button, 1, 4, 1, 1)
    button.connect("clicked", lambda _: print("|".join([f.get_text() for f in fields] + [combo.get_selected_item().get_string(), str(check.get_active())]), flush=True))
    w.present()
app = Gtk.Application(application_id="test.orders"); app.connect("activate", start); app.run()
`,
	"Qt 6": `
from PyQt6.QtWidgets import *
app = QApplication([]); w = QWidget(); w.setWindowTitle("Orders"); form = QFormLayout(w)
fields = [QLineEdit(), QLineEdit()]; form.addRow("Order no.", fields[0]); form.addRow("Customer", fields[1])
combo = QComboBox(); combo.addItems(["standard", "express"]); form.addRow("Delivery", combo)
check = QCheckBox("Gift wrap"); form.addRow(check)
button = QPushButton("Add order"); form.addRow(button)
button.clicked.connect(lambda: print("|".join([f.text() for f in fields] + [combo.currentText(), str(check.isChecked())]), flush=True))
w.show(); app.exec()
`,
}

// TestManyEvents checks that a display still answers after more events than
// the X library holds. The server tells every client of each change of the
// keyboard layout, and a character that the layout lacks takes two to type.
func TestManyEvents(t *testing.T) {
	if os.Getenv("DAGU_DESKTOP_E2E") != "1" {
		t.Skip("set DAGU_DESKTOP_E2E=1 on an X display")
	}
	d, err := openDisplay()
	require.NoError(t, err)
	defer d.conn.Close()

	for range 6000 {
		xproto.ChangeKeyboardMapping(d.conn, 1, d.setup.MaxKeycode, 1, []xproto.Keysym{0})
	}
	answered := make(chan error, 1)
	go func() {
		_, _, err := d.Position()
		answered <- err
	}()

	select {
	case err := <-answered:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the display does not answer")
	}
}

// TestLinuxForm fills a form in by its elements alone and reads what the
// application got.
func TestLinuxForm(t *testing.T) {
	if os.Getenv("DAGU_DESKTOP_E2E") != "1" {
		t.Skip("set DAGU_DESKTOP_E2E=1 on an X display with a window manager, python3-gi, and python3-pyqt6")
	}
	for toolkit, form := range linuxForms {
		t.Run(toolkit, func(t *testing.T) {
			elements, err := OpenElements()
			require.NoError(t, err)
			defer func() { _ = elements.Close() }()
			driver, err := Open()
			require.NoError(t, err)
			defer func() { _ = driver.Close() }()

			app := exec.Command("python3", "-c", form)
			app.Stderr = os.Stderr
			stdout, err := app.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, app.Start())
			defer func() { _ = app.Process.Kill(); _ = app.Wait() }()

			find := func(role, name string) Element {
				var found []Element
				require.EventuallyWithT(t, func(c *assert.CollectT) {
					var err error
					found, err = elements.Find(Selector{Role: role, Name: name})
					require.NoError(c, err)
					require.Len(c, found, 1)
				}, 10*time.Second, 50*time.Millisecond, "%s %q", role, name)
				return found[0]
			}
			for name, text := range map[string]string{"Order no.": "A-1001 (x)", "Customer": "東京商事 café"} {
				require.NoError(t, elements.Focus(find(RoleTextField, name)))
				focused, err := elements.Focused()
				require.NoError(t, err)
				assert.Equal(t, name, focused.Name)
				require.NoError(t, driver.Type(t.Context(), text))
				assert.EventuallyWithT(t, func(c *assert.CollectT) { assert.Equal(c, text, find(RoleTextField, name).Value) }, time.Second, 20*time.Millisecond)
			}
			assert.Equal(t, "standard", find(RoleComboBox, "Delivery").Value)
			assert.Equal(t, "false", find(RoleCheckbox, "Gift wrap").Value)
			require.NoError(t, elements.Apply(find(RoleCheckbox, "Gift wrap"), PatternToggle, ""))
			assert.EventuallyWithT(t, func(c *assert.CollectT) { assert.Equal(c, "true", find(RoleCheckbox, "Gift wrap").Value) }, time.Second, 20*time.Millisecond)

			button := find(RoleButton, "Add order")
			at, err := elements.At(button.Bounds.Min.X+4, button.Bounds.Min.Y+4)
			require.NoError(t, err)
			assert.Equal(t, "Add order", at.Name)

			window := driver.FocusedWindow()
			assert.Equal(t, "Orders", window.Title)
			require.True(t, button.Bounds.In(window.Bounds), "%v in %v", button.Bounds, window.Bounds)
			picture, err := driver.CaptureApps([]string{window.App})
			require.NoError(t, err)
			assert.Equal(t, window.Bounds, picture.Image.Bounds())
			screen, err := driver.Screenshot()
			require.NoError(t, err)
			centre := button.Bounds.Min.Add(image.Pt(3, button.Bounds.Dy()/2))
			assert.Equal(t, screen.RGBAAt(centre.X, centre.Y), picture.Image.RGBAAt(centre.X, centre.Y))
			// Someone who watches sees the window over a connection of their own.
			viewer, err := OpenViewer()
			require.NoError(t, err)
			defer func() { _ = viewer.Close() }()
			watched, err := viewer.CaptureApps([]string{window.App})
			require.NoError(t, err)
			assert.Equal(t, picture.Image.RGBAAt(centre.X, centre.Y), watched.Image.RGBAAt(centre.X, centre.Y))

			require.NoError(t, elements.Apply(button, PatternInvoke, ""))
			line := make(chan string, 1)
			go func() {
				buf := make([]byte, 256)
				n, _ := stdout.Read(buf)
				line <- string(buf[:n])
			}()
			select {
			case got := <-line:
				assert.Equal(t, "A-1001 (x)|東京商事 café|standard|True\n", got)
			case <-time.After(3 * time.Second):
				t.Error("the button did nothing")
			}
		})
	}
}
