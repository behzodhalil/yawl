package systemdbus

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestTransientProps(t *testing.T) {
	argv := []string{"/usr/bin/yawl", "guard", "--x"}
	props := transientProps(argv)
	if len(props) != 2 {
		t.Fatalf("props = %d", len(props))
	}
	if props[0].Name != "ExecStart" {
		t.Fatalf("first = %q", props[0].Name)
	}
	want := []execStart{{Path: "/usr/bin/yawl", Argv: argv, IgnoreFailure: false}}
	if !reflect.DeepEqual(props[0].Value.Value(), want) {
		t.Fatalf("ExecStart = %#v", props[0].Value.Value())
	}
	if props[0].Value.Signature().String() != "a(sasb)" {
		t.Fatalf("signature = %s", props[0].Value.Signature())
	}
	if props[1].Name != "CollectMode" || props[1].Value.Value() != "inactive-or-failed" {
		t.Fatalf("CollectMode = %#v", props[1])
	}
}

func TestAvailableFalseWhenBusFails(t *testing.T) {
	b := Bus{Connect: func(context.Context) (*dbus.Conn, error) { return nil, errors.New("no bus") }}
	if b.Available(context.Background()) {
		t.Fatal("available with failing bus")
	}
	if err := b.Restart(context.Background(), "x.service"); err == nil {
		t.Fatal("restart without bus succeeded")
	}
}

func TestStartTransientNeedsArgv(t *testing.T) {
	if err := (Bus{}).StartTransient(context.Background(), "n", nil); err == nil {
		t.Fatal("empty argv accepted")
	}
}

func TestUint32Property(t *testing.T) {
	n, err := uint32Property(dbus.MakeVariant(uint32(42)))
	if err != nil || n != 42 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	if _, err := uint32Property(dbus.MakeVariant("42")); err == nil {
		t.Fatal("wrong type accepted")
	}
}

func TestConnectErrorsPropagate(t *testing.T) {
	b := Bus{Connect: func(context.Context) (*dbus.Conn, error) { return nil, errors.New("no bus") }}
	if err := b.StartTransient(context.Background(), "n", []string{"/bin/true"}); err == nil {
		t.Fatal("StartTransient without bus succeeded")
	}
	if _, _, err := b.Service(context.Background(), "x.service"); err == nil {
		t.Fatal("Service without bus succeeded")
	}
}

func TestStartAndStateWithoutBus(t *testing.T) {
	b := Bus{Connect: func(context.Context) (*dbus.Conn, error) { return nil, errors.New("no bus") }}
	if err := b.Start(context.Background(), "apt-daily-upgrade.service"); err == nil {
		t.Fatal("start without bus succeeded")
	}
	if s := b.State(context.Background(), "apt-daily-upgrade.service"); s != "" {
		t.Fatalf("state without bus = %q", s)
	}
}
