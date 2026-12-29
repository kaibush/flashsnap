//go:build linux

package tray

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
)

const (
	sniPath      = dbus.ObjectPath("/StatusNotifierItem")
	sniMenuPath  = dbus.ObjectPath("/MenuBar")
	sniInterface = "org.kde.StatusNotifierItem"
	menuIface    = "com.canonical.dbusmenu"
	propsIface   = "org.freedesktop.DBus.Properties"
	watcherName  = "org.kde.StatusNotifierWatcher"
	watcherPath  = dbus.ObjectPath("/StatusNotifierWatcher")
)

// sniPixmap matches the StatusNotifierItem D-Bus signature (iiay).
type sniPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

// sniToolTip matches the StatusNotifierItem D-Bus signature (sa(iiay)ss).
type sniToolTip struct {
	IconName    string
	IconPixmap  []sniPixmap
	Title       string
	Description string
}

// menuLayoutItem matches the Canonical DBusMenu layout node signature (ia{sv}av).
type menuLayoutItem struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

// menuGroupProp matches DBusMenu GetGroupProperties output element (ia{sv}).
type menuGroupProp struct {
	ID         int32
	Properties map[string]dbus.Variant
}

// menuEventItem matches DBusMenu EventGroup input element (isvu).
type menuEventItem struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

type sniTray struct {
	conn *dbus.Conn
	cb   Callbacks

	idlePixmaps []sniPixmap
	recPixmaps  []sniPixmap

	mu       sync.Mutex
	revision uint32
	items    []MenuItem
	closed   bool

	closeOnce sync.Once
	done      chan struct{}
}

func startSNI(ctx context.Context, cb Callbacks) (*sniTray, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("sni connect session bus: %w", err)
	}

	cleanupConn := func() {
		_ = conn.Close()
	}

	// Probe StatusNotifierWatcher and verify a host is registered before exporting.
	watcher := conn.Object(watcherName, watcherPath)
	var hostVar dbus.Variant
	if err := watcher.CallWithContext(
		ctx,
		propsIface+".Get",
		0,
		watcherName,
		"IsStatusNotifierHostRegistered",
	).Store(&hostVar); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni watcher unavailable: %w", err)
	}
	registered, ok := hostVar.Value().(bool)
	if !ok || !registered {
		cleanupConn()
		return nil, errors.New("sni: no StatusNotifierHost registered")
	}

	names := conn.Names()
	if len(names) == 0 || names[0] == "" {
		cleanupConn()
		return nil, errors.New("sni: session bus has no unique name")
	}

	t := &sniTray{
		conn: conn,
		cb:   cb,
		idlePixmaps: []sniPixmap{
			{Width: 24, Height: 24, Data: RenderIconARGBNetwork(24, false)},
			{Width: 32, Height: 32, Data: RenderIconARGBNetwork(32, false)},
		},
		recPixmaps: []sniPixmap{
			{Width: 24, Height: 24, Data: RenderIconARGBNetwork(24, true)},
			{Width: 32, Height: 32, Data: RenderIconARGBNetwork(32, true)},
		},
		revision: 1,
		items:    BuildMenuItems(safeGetState(cb)),
		done:     make(chan struct{}),
	}

	itemObj := &sniItemObject{tray: t}
	itemProps := &sniItemProperties{tray: t}
	menuObj := &sniMenuObject{tray: t}
	menuProps := &sniMenuProperties{}

	if err := conn.Export(itemObj, sniPath, sniInterface); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni export item: %w", err)
	}
	if err := conn.Export(itemProps, sniPath, propsIface); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni export item properties: %w", err)
	}
	if err := conn.Export(introspect.Introspectable(sniItemIntrospectXML), sniPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni export item introspect: %w", err)
	}

	if err := conn.Export(menuObj, sniMenuPath, menuIface); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni export menu: %w", err)
	}
	if err := conn.Export(menuProps, sniMenuPath, propsIface); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni export menu properties: %w", err)
	}
	if err := conn.Export(introspect.Introspectable(sniMenuIntrospectXML), sniMenuPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		cleanupConn()
		return nil, fmt.Errorf("sni export menu introspect: %w", err)
	}

	_ = conn.Export(introspect.Introspectable(sniRootIntrospectXML), dbus.ObjectPath("/"), "org.freedesktop.DBus.Introspectable")

	if err := watcher.CallWithContext(
		ctx,
		watcherName+".RegisterStatusNotifierItem",
		0,
		names[0],
	).Err; err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("sni register item: %w", err)
	}

	go func() {
		select {
		case <-ctx.Done():
			_ = t.Close()
		case <-t.done:
		}
	}()

	return t, nil
}

func (t *sniTray) Backend() string {
	return "sni"
}

func (t *sniTray) Refresh() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.revision++
	rev := t.revision
	t.items = BuildMenuItems(safeGetState(t.cb))
	conn := t.conn
	t.mu.Unlock()

	if conn != nil {
		_ = conn.Emit(sniPath, sniInterface+".NewIcon")
		_ = conn.Emit(sniPath, sniInterface+".NewToolTip")
		_ = conn.Emit(sniMenuPath, menuIface+".LayoutUpdated", rev, int32(0))
	}
}

func (t *sniTray) Close() error {
	var closeErr error
	t.closeOnce.Do(func() {
		close(t.done)
		t.mu.Lock()
		t.closed = true
		conn := t.conn
		t.mu.Unlock()

		if conn != nil {
			_ = conn.Export(nil, sniPath, sniInterface)
			_ = conn.Export(nil, sniPath, propsIface)
			_ = conn.Export(nil, sniPath, "org.freedesktop.DBus.Introspectable")
			_ = conn.Export(nil, sniMenuPath, menuIface)
			_ = conn.Export(nil, sniMenuPath, propsIface)
			_ = conn.Export(nil, sniMenuPath, "org.freedesktop.DBus.Introspectable")
			_ = conn.Export(nil, dbus.ObjectPath("/"), "org.freedesktop.DBus.Introspectable")
			closeErr = conn.Close()
		}
	})
	return closeErr
}

func (t *sniTray) currentSnapshot() (uint32, []MenuItem) {
	items := BuildMenuItems(safeGetState(t.cb))
	t.mu.Lock()
	t.items = items
	rev := t.revision
	t.mu.Unlock()
	return rev, items
}

func (t *sniTray) bumpSnapshot() uint32 {
	items := BuildMenuItems(safeGetState(t.cb))
	t.mu.Lock()
	t.revision++
	t.items = items
	rev := t.revision
	t.mu.Unlock()
	return rev
}

func (t *sniTray) findActionByID(id int32) (Action, bool) {
	t.mu.Lock()
	items := t.items
	t.mu.Unlock()
	for _, it := range items {
		if it.ID == id {
			if it.Separator || !it.Enabled || it.Action == "" {
				return "", false
			}
			return it.Action, true
		}
	}
	// Fallback to freshly built items in case an event arrives right after a state change.
	for _, it := range BuildMenuItems(safeGetState(t.cb)) {
		if it.ID == id {
			if it.Separator || !it.Enabled || it.Action == "" {
				return "", false
			}
			return it.Action, true
		}
	}
	return "", false
}

// --- org.kde.StatusNotifierItem object ---

type sniItemObject struct {
	tray *sniTray
}

func (o *sniItemObject) Activate(x, y int32) *dbus.Error {
	dispatchAction(o.tray.cb, ActionRegion)
	return nil
}

func (o *sniItemObject) SecondaryActivate(x, y int32) *dbus.Error {
	dispatchAction(o.tray.cb, ActionSettings)
	return nil
}

func (o *sniItemObject) ContextMenu(x, y int32) *dbus.Error {
	return nil
}

func (o *sniItemObject) Scroll(delta int32, orientation string) *dbus.Error {
	return nil
}

// --- org.freedesktop.DBus.Properties for /StatusNotifierItem ---

type sniItemProperties struct {
	tray *sniTray
}

func (p *sniItemProperties) allProps() map[string]dbus.Variant {
	st := safeGetState(p.tray.cb)
	pix := p.tray.idlePixmaps
	desc := "Click: Region Shot | Right-click: Menu"
	if st.Recording {
		pix = p.tray.recPixmaps
		if mode := strings.TrimSpace(st.ActiveMode); mode != "" {
			desc = fmt.Sprintf("Recording %s | Right-click: Menu", mode)
		} else {
			desc = "Recording | Right-click: Menu"
		}
	}
	return map[string]dbus.Variant{
		"Category":            dbus.MakeVariant("ApplicationStatus"),
		"Id":                  dbus.MakeVariant("flashsnap"),
		"Title":               dbus.MakeVariant("flashsnap"),
		"Status":              dbus.MakeVariant("Active"),
		"WindowId":            dbus.MakeVariant(uint32(0)),
		"IconName":            dbus.MakeVariant(""),
		"IconPixmap":          dbus.MakeVariant(pix),
		"OverlayIconName":     dbus.MakeVariant(""),
		"OverlayIconPixmap":   dbus.MakeVariant([]sniPixmap{}),
		"AttentionIconName":   dbus.MakeVariant(""),
		"AttentionIconPixmap": dbus.MakeVariant([]sniPixmap{}),
		"AttentionMovieName":  dbus.MakeVariant(""),
		"ToolTip": dbus.MakeVariant(sniToolTip{
			IconName:    "",
			IconPixmap:  []sniPixmap{},
			Title:       "flashsnap",
			Description: desc,
		}),
		"ItemIsMenu": dbus.MakeVariant(false),
		"Menu":       dbus.MakeVariant(sniMenuPath),
	}
}

func (p *sniItemProperties) Get(iface, prop string) (dbus.Variant, *dbus.Error) {
	if iface != "" && iface != sniInterface {
		return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown interface: " + iface})
	}
	props := p.allProps()
	if v, ok := props[prop]; ok {
		return v, nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown property: " + prop})
}

func (p *sniItemProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != "" && iface != sniInterface {
		return nil, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown interface: " + iface})
	}
	return p.allProps(), nil
}

func (p *sniItemProperties) Set(iface, prop string, val dbus.Variant) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.PropertyReadOnly", []interface{}{"property is read-only: " + prop})
}

// --- com.canonical.dbusmenu object ---

type sniMenuObject struct {
	tray *sniTray
}

func itemProperties(it MenuItem, filter []string) map[string]dbus.Variant {
	var all map[string]dbus.Variant
	if it.Separator {
		all = map[string]dbus.Variant{
			"type":    dbus.MakeVariant("separator"),
			"visible": dbus.MakeVariant(true),
		}
	} else {
		all = map[string]dbus.Variant{
			"type":    dbus.MakeVariant("standard"),
			"label":   dbus.MakeVariant(it.Label),
			"enabled": dbus.MakeVariant(it.Enabled),
			"visible": dbus.MakeVariant(true),
		}
	}
	if len(filter) == 0 {
		return all
	}
	filtered := make(map[string]dbus.Variant, len(filter))
	for _, name := range filter {
		if v, ok := all[name]; ok {
			filtered[name] = v
		}
	}
	return filtered
}

func rootProperties(filter []string) map[string]dbus.Variant {
	all := map[string]dbus.Variant{
		"children-display": dbus.MakeVariant("submenu"),
	}
	if len(filter) == 0 {
		return all
	}
	filtered := make(map[string]dbus.Variant, len(filter))
	for _, name := range filter {
		if v, ok := all[name]; ok {
			filtered[name] = v
		}
	}
	return filtered
}

func (m *sniMenuObject) GetLayout(parentID int32, recursionDepth int32, propertyNames []string) (uint32, menuLayoutItem, *dbus.Error) {
	rev, items := m.tray.currentSnapshot()
	if parentID == 0 {
		root := menuLayoutItem{
			ID:         0,
			Properties: rootProperties(propertyNames),
			Children:   []dbus.Variant{},
		}
		if recursionDepth != 0 {
			children := make([]dbus.Variant, 0, len(items))
			for _, it := range items {
				child := menuLayoutItem{
					ID:         it.ID,
					Properties: itemProperties(it, propertyNames),
					Children:   []dbus.Variant{},
				}
				children = append(children, dbus.MakeVariant(child))
			}
			root.Children = children
		}
		return rev, root, nil
	}

	for _, it := range items {
		if it.ID == parentID {
			return rev, menuLayoutItem{
				ID:         it.ID,
				Properties: itemProperties(it, propertyNames),
				Children:   []dbus.Variant{},
			}, nil
		}
	}

	return rev, menuLayoutItem{
		ID:         parentID,
		Properties: map[string]dbus.Variant{},
		Children:   []dbus.Variant{},
	}, nil
}

func (m *sniMenuObject) GetGroupProperties(ids []int32, propertyNames []string) ([]menuGroupProp, *dbus.Error) {
	_, items := m.tray.currentSnapshot()
	if len(ids) == 0 {
		out := make([]menuGroupProp, 0, len(items)+1)
		out = append(out, menuGroupProp{ID: 0, Properties: rootProperties(propertyNames)})
		for _, it := range items {
			out = append(out, menuGroupProp{ID: it.ID, Properties: itemProperties(it, propertyNames)})
		}
		return out, nil
	}

	byID := make(map[int32]MenuItem, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	out := make([]menuGroupProp, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			out = append(out, menuGroupProp{ID: 0, Properties: rootProperties(propertyNames)})
			continue
		}
		if it, ok := byID[id]; ok {
			out = append(out, menuGroupProp{ID: it.ID, Properties: itemProperties(it, propertyNames)})
		}
	}
	return out, nil
}

func (m *sniMenuObject) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	_, items := m.tray.currentSnapshot()
	if id == 0 {
		if v, ok := rootProperties(nil)[name]; ok {
			return v, nil
		}
		return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown root property: " + name})
	}
	for _, it := range items {
		if it.ID == id {
			if v, ok := itemProperties(it, nil)[name]; ok {
				return v, nil
			}
			return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown property: " + name})
		}
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{fmt.Sprintf("unknown menu id: %d", id)})
}

func (m *sniMenuObject) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if eventID == "clicked" {
		if act, ok := m.tray.findActionByID(id); ok {
			dispatchAction(m.tray.cb, act)
		}
	}
	return nil
}

func (m *sniMenuObject) EventGroup(events []menuEventItem) ([]int32, *dbus.Error) {
	for _, ev := range events {
		if ev.EventID == "clicked" {
			if act, ok := m.tray.findActionByID(ev.ID); ok {
				dispatchAction(m.tray.cb, act)
			}
		}
	}
	return []int32{}, nil
}

func (m *sniMenuObject) AboutToShow(id int32) (bool, *dbus.Error) {
	m.tray.bumpSnapshot()
	return true, nil
}

func (m *sniMenuObject) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	m.tray.bumpSnapshot()
	updates := make([]int32, len(ids))
	copy(updates, ids)
	return updates, []int32{}, nil
}

// --- org.freedesktop.DBus.Properties for /MenuBar ---

type sniMenuProperties struct{}

func (p *sniMenuProperties) allProps() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Version":       dbus.MakeVariant(uint32(3)),
		"TextDirection": dbus.MakeVariant("ltr"),
		"Status":        dbus.MakeVariant("normal"),
		"IconThemePath": dbus.MakeVariant([]string{}),
	}
}

func (p *sniMenuProperties) Get(iface, prop string) (dbus.Variant, *dbus.Error) {
	if iface != "" && iface != menuIface {
		return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown interface: " + iface})
	}
	if v, ok := p.allProps()[prop]; ok {
		return v, nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown property: " + prop})
}

func (p *sniMenuProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != "" && iface != menuIface {
		return nil, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []interface{}{"unknown interface: " + iface})
	}
	return p.allProps(), nil
}

func (p *sniMenuProperties) Set(iface, prop string, val dbus.Variant) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.PropertyReadOnly", []interface{}{"property is read-only: " + prop})
}

const sniRootIntrospectXML = `<node>
  <interface name="org.freedesktop.DBus.Introspectable">
    <method name="Introspect">
      <arg name="xml" type="s" direction="out"/>
    </method>
  </interface>
  <node name="StatusNotifierItem"/>
  <node name="MenuBar"/>
</node>`

const sniItemIntrospectXML = `<node>
  <interface name="org.kde.StatusNotifierItem">
    <method name="ContextMenu">
      <arg name="x" type="i" direction="in"/>
      <arg name="y" type="i" direction="in"/>
    </method>
    <method name="Activate">
      <arg name="x" type="i" direction="in"/>
      <arg name="y" type="i" direction="in"/>
    </method>
    <method name="SecondaryActivate">
      <arg name="x" type="i" direction="in"/>
      <arg name="y" type="i" direction="in"/>
    </method>
    <method name="Scroll">
      <arg name="delta" type="i" direction="in"/>
      <arg name="orientation" type="s" direction="in"/>
    </method>
    <signal name="NewTitle"/>
    <signal name="NewIcon"/>
    <signal name="NewAttentionIcon"/>
    <signal name="NewOverlayIcon"/>
    <signal name="NewToolTip"/>
    <signal name="NewStatus">
      <arg name="status" type="s"/>
    </signal>
    <property name="Category" type="s" access="read"/>
    <property name="Id" type="s" access="read"/>
    <property name="Title" type="s" access="read"/>
    <property name="Status" type="s" access="read"/>
    <property name="WindowId" type="u" access="read"/>
    <property name="IconName" type="s" access="read"/>
    <property name="IconPixmap" type="a(iiay)" access="read"/>
    <property name="OverlayIconName" type="s" access="read"/>
    <property name="OverlayIconPixmap" type="a(iiay)" access="read"/>
    <property name="AttentionIconName" type="s" access="read"/>
    <property name="AttentionIconPixmap" type="a(iiay)" access="read"/>
    <property name="AttentionMovieName" type="s" access="read"/>
    <property name="ToolTip" type="(sa(iiay)ss)" access="read"/>
    <property name="ItemIsMenu" type="b" access="read"/>
    <property name="Menu" type="o" access="read"/>
  </interface>
  <interface name="org.freedesktop.DBus.Properties">
    <method name="Get">
      <arg name="interface" type="s" direction="in"/>
      <arg name="property" type="s" direction="in"/>
      <arg name="value" type="v" direction="out"/>
    </method>
    <method name="GetAll">
      <arg name="interface" type="s" direction="in"/>
      <arg name="properties" type="a{sv}" direction="out"/>
    </method>
    <method name="Set">
      <arg name="interface" type="s" direction="in"/>
      <arg name="property" type="s" direction="in"/>
      <arg name="value" type="v" direction="in"/>
    </method>
  </interface>
  <interface name="org.freedesktop.DBus.Introspectable">
    <method name="Introspect">
      <arg name="xml" type="s" direction="out"/>
    </method>
  </interface>
</node>`

const sniMenuIntrospectXML = `<node>
  <interface name="com.canonical.dbusmenu">
    <method name="GetLayout">
      <arg name="parentId" type="i" direction="in"/>
      <arg name="recursionDepth" type="i" direction="in"/>
      <arg name="propertyNames" type="as" direction="in"/>
      <arg name="revision" type="u" direction="out"/>
      <arg name="layout" type="(ia{sv}av)" direction="out"/>
    </method>
    <method name="GetGroupProperties">
      <arg name="ids" type="ai" direction="in"/>
      <arg name="propertyNames" type="as" direction="in"/>
      <arg name="properties" type="a(ia{sv})" direction="out"/>
    </method>
    <method name="GetProperty">
      <arg name="id" type="i" direction="in"/>
      <arg name="name" type="s" direction="in"/>
      <arg name="value" type="v" direction="out"/>
    </method>
    <method name="Event">
      <arg name="id" type="i" direction="in"/>
      <arg name="eventId" type="s" direction="in"/>
      <arg name="data" type="v" direction="in"/>
      <arg name="timestamp" type="u" direction="in"/>
    </method>
    <method name="EventGroup">
      <arg name="events" type="a(isvu)" direction="in"/>
      <arg name="idErrors" type="ai" direction="out"/>
    </method>
    <method name="AboutToShow">
      <arg name="id" type="i" direction="in"/>
      <arg name="needUpdate" type="b" direction="out"/>
    </method>
    <method name="AboutToShowGroup">
      <arg name="ids" type="ai" direction="in"/>
      <arg name="updatesNeeded" type="ai" direction="out"/>
      <arg name="idErrors" type="ai" direction="out"/>
    </method>
    <signal name="ItemsPropertiesUpdated">
      <arg name="updatedProps" type="a(ia{sv})"/>
      <arg name="removedProps" type="a(ias)"/>
    </signal>
    <signal name="LayoutUpdated">
      <arg name="revision" type="u"/>
      <arg name="parent" type="i"/>
    </signal>
    <signal name="ItemActivationRequested">
      <arg name="id" type="i"/>
      <arg name="timestamp" type="u"/>
    </signal>
    <property name="Version" type="u" access="read"/>
    <property name="TextDirection" type="s" access="read"/>
    <property name="Status" type="s" access="read"/>
    <property name="IconThemePath" type="as" access="read"/>
  </interface>
  <interface name="org.freedesktop.DBus.Properties">
    <method name="Get">
      <arg name="interface" type="s" direction="in"/>
      <arg name="property" type="s" direction="in"/>
      <arg name="value" type="v" direction="out"/>
    </method>
    <method name="GetAll">
      <arg name="interface" type="s" direction="in"/>
      <arg name="properties" type="a{sv}" direction="out"/>
    </method>
    <method name="Set">
      <arg name="interface" type="s" direction="in"/>
      <arg name="property" type="s" direction="in"/>
      <arg name="value" type="v" direction="in"/>
    </method>
  </interface>
  <interface name="org.freedesktop.DBus.Introspectable">
    <method name="Introspect">
      <arg name="xml" type="s" direction="out"/>
    </method>
  </interface>
</node>`
