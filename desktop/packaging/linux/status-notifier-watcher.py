# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Stands in for the StatusNotifierWatcher of a desktop with a tray, such as
# KDE Plasma or GNOME with the AppIndicator extension, on the session bus:
# the app shows its tray icon once one runs. Each item that registers is
# written to the file that the argument names, as "<bus name> <path>", for
# check-service.sh to read the item's menu.
#
#   python3 status-notifier-watcher.py <items file>
import sys

from gi.repository import Gio, GLib

NAME = "org.kde.StatusNotifierWatcher"
PATH = "/StatusNotifierWatcher"
INTERFACE = """
<node>
  <interface name="org.kde.StatusNotifierWatcher">
    <method name="RegisterStatusNotifierItem">
      <arg name="service" type="s" direction="in"/>
    </method>
    <method name="RegisterStatusNotifierHost">
      <arg name="service" type="s" direction="in"/>
    </method>
    <property name="RegisteredStatusNotifierItems" type="as" access="read"/>
    <property name="IsStatusNotifierHostRegistered" type="b" access="read"/>
    <property name="ProtocolVersion" type="i" access="read"/>
    <signal name="StatusNotifierItemRegistered">
      <arg type="s"/>
    </signal>
    <signal name="StatusNotifierItemUnregistered">
      <arg type="s"/>
    </signal>
    <signal name="StatusNotifierHostRegistered"/>
  </interface>
</node>
"""
# The path of an item that registers by its bus name.
DEFAULT_ITEM_PATH = "/StatusNotifierItem"

items_file = sys.argv[1]
items = []


def method_call(connection, sender, path, interface, method, parameters, invocation):
    if method == "RegisterStatusNotifierItem":
        (service,) = parameters.unpack()
        # An item names its path on the bus of its sender, or its bus name.
        if service.startswith("/"):
            bus_name, item_path = sender, service
        else:
            bus_name, item_path = service, DEFAULT_ITEM_PATH
        items.append(bus_name + item_path)
        with open(items_file, "a") as file:
            file.write(f"{bus_name} {item_path}\n")
        connection.emit_signal(
            None,
            PATH,
            NAME,
            "StatusNotifierItemRegistered",
            GLib.Variant("(s)", (bus_name + item_path,)),
        )
    invocation.return_value(None)


def get_property(connection, sender, path, interface, name):
    values = {
        "RegisteredStatusNotifierItems": GLib.Variant("as", items),
        "IsStatusNotifierHostRegistered": GLib.Variant("b", True),
        "ProtocolVersion": GLib.Variant("i", 0),
    }
    return values[name]


def bus_acquired(connection, name):
    info = Gio.DBusNodeInfo.new_for_xml(INTERFACE).interfaces[0]
    connection.register_object_with_closures(PATH, info, method_call, get_property, None)


Gio.bus_own_name(
    Gio.BusType.SESSION, NAME, Gio.BusNameOwnerFlags.NONE, bus_acquired, None, None
)
GLib.MainLoop().run()
