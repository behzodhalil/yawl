package systemdbus

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

const (
	dest         = "org.freedesktop.systemd1"
	managerPath  = "/org/freedesktop/systemd1"
	manager      = "org.freedesktop.systemd1.Manager"
	serviceIface = "org.freedesktop.systemd1.Service"
	unitIface    = "org.freedesktop.systemd1.Unit"
	propsGet     = "org.freedesktop.DBus.Properties.Get"
)

type Bus struct {
	Connect func(ctx context.Context) (*dbus.Conn, error)
}

type property struct {
	Name  string
	Value dbus.Variant
}

type execStart struct {
	Path          string
	Argv          []string
	IgnoreFailure bool
}

type auxUnit struct {
	Name  string
	Props []property
}

func transientProps(argv []string) []property {
	return []property{
		{"ExecStart", dbus.MakeVariant([]execStart{{Path: argv[0], Argv: argv}})},
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
	}
}

func uint32Property(v dbus.Variant) (uint32, error) {
	n, ok := v.Value().(uint32)
	if !ok {
		return 0, fmt.Errorf("systemdbus: property is %T, not uint32", v.Value())
	}
	return n, nil
}

func wrap(method, unit string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("systemd %s %s: %w", method, unit, err)
}

func (b Bus) call(ctx context.Context, f func(*dbus.Conn) error) error {
	connect := b.Connect
	if connect == nil {
		connect = func(ctx context.Context) (*dbus.Conn, error) {
			return dbus.ConnectSystemBus(dbus.WithContext(ctx))
		}
	}
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return f(conn)
}

func (b Bus) Available(ctx context.Context) bool {
	return b.call(ctx, func(c *dbus.Conn) error {
		var v dbus.Variant
		return c.Object(dest, managerPath).CallWithContext(ctx, propsGet, 0, manager, "Version").Store(&v)
	}) == nil
}

func (b Bus) StartTransient(ctx context.Context, name string, argv []string) error {
	if len(argv) == 0 {
		return errors.New("systemdbus: empty argv")
	}
	return b.call(ctx, func(c *dbus.Conn) error {
		var job dbus.ObjectPath
		return wrap("StartTransientUnit", name, c.Object(dest, managerPath).CallWithContext(ctx, manager+".StartTransientUnit", 0, name, "fail", transientProps(argv), []auxUnit{}).Store(&job))
	})
}

func (b Bus) Restart(ctx context.Context, unit string) error {
	return b.call(ctx, func(c *dbus.Conn) error {
		var job dbus.ObjectPath
		return wrap("RestartUnit", unit, c.Object(dest, managerPath).CallWithContext(ctx, manager+".RestartUnit", 0, unit, "replace").Store(&job))
	})
}

func (b Bus) Start(ctx context.Context, unit string) error {
	return b.call(ctx, func(c *dbus.Conn) error {
		var job dbus.ObjectPath
		return c.Object(dest, managerPath).CallWithContext(ctx, manager+".StartUnit", 0, unit, "replace").Store(&job)
	})
}

func (b Bus) State(ctx context.Context, unit string) string {
	var state string
	b.call(ctx, func(c *dbus.Conn) error {
		var path dbus.ObjectPath
		if err := c.Object(dest, managerPath).CallWithContext(ctx, manager+".LoadUnit", 0, unit).Store(&path); err != nil {
			return err
		}
		var v dbus.Variant // GetProperty takes no context: a hung systemd would hold the command
		err := c.Object(dest, path).CallWithContext(ctx, propsGet, 0, unitIface, "ActiveState").Store(&v)
		if err == nil {
			state, _ = v.Value().(string)
		}
		return err
	})
	return state
}

func (b Bus) Service(ctx context.Context, unit string) (mainPID uint32, restarts uint32, err error) {
	err = b.call(ctx, func(c *dbus.Conn) error {
		var path dbus.ObjectPath
		if err := c.Object(dest, managerPath).CallWithContext(ctx, manager+".LoadUnit", 0, unit).Store(&path); err != nil {
			return wrap("LoadUnit", unit, err)
		}
		get := func(name string) (uint32, error) {
			var v dbus.Variant
			if err := c.Object(dest, path).CallWithContext(ctx, propsGet, 0, serviceIface, name).Store(&v); err != nil {
				return 0, wrap("Get "+name, unit, err)
			}
			return uint32Property(v)
		}
		var err error
		if mainPID, err = get("MainPID"); err != nil {
			return err
		}
		restarts, err = get("NRestarts")
		return err
	})
	return
}
