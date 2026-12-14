package managed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"lmhcan/internal/canbus"
	"lmhcan/internal/modbus"
	"lmhcan/internal/publish"
	"lmhcan/internal/serialport"
)

// A PACE BMS on a fake serial port: registers 0-39 are enough for a reading.
func fakePace() *serialport.Fake {
	regs := map[uint16]uint16{0: uint16(0xFFFF - 69), 1: 5595, 2: 99, 3: 100, 37: 544, 39: 2000}
	return &serialport.Fake{Respond: func(req []byte) []byte {
		s, start, n, ok := modbus.ParseRequest(req)
		if !ok || s != 1 {
			return nil
		}
		out := make([]uint16, n)
		for i := range out {
			out[i] = regs[start+uint16(i)]
		}
		return modbus.BuildReply(1, out)
	}}
}

type opened struct {
	mu    sync.Mutex
	paths []string
	ports []*serialport.Fake
	can   []string // interfaces set up, "can1@250000"
}

func newManager(t *testing.T, pub publish.Publisher, o *opened) *Manager {
	return &Manager{
		Base: "lmh/abc", Pub: pub, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Ports:    map[string]string{"RS485-3": "/dev/ttyACM1", "CAN-1": "can1"},
		Interval: 20 * time.Millisecond, StaleAfter: time.Second,
		OpenSerial: func(path string, c serialport.Config) (serialport.Port, error) {
			if path == "/dev/ttyUSB9" {
				return nil, errors.New("no such file or directory")
			}
			f := fakePace()
			o.mu.Lock()
			o.paths, o.ports = append(o.paths, path), append(o.ports, f)
			o.mu.Unlock()
			return f, nil
		},
		OpenCAN: func(string) (canbus.Bus, error) { return canbus.NewFake(), nil },
		SetupCAN: func(iface string, bitrate int, listenOnly bool) error {
			o.mu.Lock()
			defer o.mu.Unlock()
			if iface == "can7" {
				return errors.New("Operation not permitted")
			}
			o.can = append(o.can, fmt.Sprintf("%s@%d", iface, bitrate))
			return nil
		},
	}
}

func one(v int) *int { return &v }

func byID(rs []Result) map[string]Result {
	out := map[string]Result{}
	for _, r := range rs {
		out[r.ID] = r
	}
	return out
}

func TestApply(t *testing.T) {
	pub := &publish.Memory{}
	o := &opened{}
	m := newManager(t, pub, o)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer m.Stop()

	bat := Device{ID: "11111111-aaaa", Type: "battery", Name: "LYTUP BMS", Link: "rs485", Protocol: "pacemodbus",
		Port: "/dev/serial/by-id/usb-FTDI_FT232R_USB_UART_A50285BI-if00-port0", Baud: 9600, Slave: one(1), Parity: "N", StopBits: 1}
	cfg := Config{V: 1, Version: 1, Devices: []Device{
		bat,
		{ID: "22", Type: "grid", Name: "Grid", Link: "rs485", Protocol: "x", Port: "RS485-3", Baud: 9600, Slave: one(1)},
		{ID: "33", Type: "battery", Name: "B2", Link: "rs485", Protocol: "nosuch", Port: "RS485-3", Baud: 9600, Slave: one(1)},
		{ID: "44", Type: "battery", Name: "B3", Link: "rs485", Protocol: "pacemodbus", Port: "RS485-1", Baud: 9600, Slave: one(1)},
		{ID: "55", Type: "battery", Name: "B4", Link: "rs485", Protocol: "pacemodbus", Port: "/dev/ttyUSB9", Baud: 9600, Slave: one(1)},
		{ID: "66", Type: "battery", Name: "B5", Link: "can", Protocol: "pylontech", Port: "can1", Baud: 250000},
		{ID: "67", Type: "battery", Name: "B5b", Link: "can", Protocol: "victron", Port: "can1", Baud: 250000},
		{ID: "68", Type: "battery", Name: "B5c", Link: "can", Protocol: "pylontech", Port: "can7", Baud: 500000},
		{ID: "69", Type: "inverter", Name: "Inv CAN", Link: "can", Protocol: "pylontech", Port: "can0", Baud: 500000},
		{ID: "77", Type: "inverter", Name: "Inv", Link: "rs485", Protocol: "pacemodbus", Port: "RS485-3", Baud: 9600, Slave: one(2)},
		{ID: "88", Type: "battery", Name: "B6", Link: "rs485", Protocol: "pacemodbus", Port: "/dev/sda1", Baud: 9600, Slave: one(1)},
	}}
	res, ok := m.Apply(ctx, cfg)
	if !ok {
		t.Fatal("not applied")
	}
	r := byID(res)
	want := map[string]string{
		"11111111-aaaa": "",
		"22":            "this LMH has no grid drivers yet",
		"33":            `no RS485 battery driver "nosuch" on this LMH`,
		"44":            "port RS485-1 is not set up on this LMH",
		"55":            "cannot open /dev/ttyUSB9: no such file or directory",
		"66":            "",
		"67":            "can1 is already used by B5 (one device per port for now)",
		"68":            "cannot set up can7 at 500000 bit/s: Operation not permitted",
		"69":            "no CAN inverter drivers on this LMH",
		"77":            `no inverter driver "pacemodbus" on this LMH`, // the type decides the driver list
		"88":            "port /dev/sda1 is not a serial device path",
	}
	for id, e := range want {
		got := r[id]
		if e == "" && got.Status != "started" || e != "" && (got.Status != "error" || got.Error != e) {
			t.Errorf("%s: %+v, want %q", id, got, e)
		}
	}

	// The battery publishes unretained readings on its own topic, no status.
	topic := "lmh/abc/dev/11111111-aaaa/state"
	var reading map[string]any
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && reading == nil; time.Sleep(20 * time.Millisecond) {
		for _, msg := range pub.Messages() {
			if strings.HasSuffix(msg.Topic, "/status") {
				t.Fatalf("status published: %s", msg.Topic)
			}
			if msg.Topic == topic {
				if msg.Retain {
					t.Fatal("state retained")
				}
				json.Unmarshal(msg.Payload, &reading)
			}
		}
	}
	if reading == nil || reading["soc_pct"] != 99.0 || reading["device"] != "LYTUP BMS" || reading["stale"] != false {
		t.Fatalf("reading = %v", reading)
	}
	if fmt.Sprint(o.can) != "[can1@250000]" {
		t.Errorf("CAN set up: %v", o.can)
	}

	// The same version again (retained config after a reconnect): ignored.
	if _, ok := m.Apply(ctx, cfg); ok {
		t.Error("same version applied twice")
	}
	// Unchanged device keeps running; a second device on the same port is refused.
	cfg2 := Config{V: 1, Version: 2, Devices: []Device{bat,
		{ID: "99", Type: "battery", Name: "Other", Link: "rs485", Protocol: "pacemodbus", Port: bat.Port, Baud: 9600, Slave: one(2)}}}
	r = byID(mustApply(t, m, ctx, cfg2))
	if r["11111111-aaaa"].Status != "started" || r["99"].Error != bat.Port+" is already used by LYTUP BMS (one device per port for now)" {
		t.Errorf("v2 = %+v", r)
	}
	if len(o.paths) != 1 {
		t.Errorf("port reopened: %v", o.paths)
	}
	// A changed device is restarted with its new settings; an empty list stops everything.
	bat.Slave = one(3)
	mustApply(t, m, ctx, Config{V: 1, Version: 3, Devices: []Device{bat}})
	if len(o.paths) != 2 || !o.ports[0].Closed {
		t.Errorf("restart: paths %v, first closed %v", o.paths, o.ports[0].Closed)
	}
	mustApply(t, m, ctx, Config{V: 1, Version: 4})
	if !o.ports[1].Closed {
		t.Error("port not closed after the device was removed")
	}
	// The LMH removed from its project and added again: the backend's numbering
	// may start over. A new list with a lower version is still applied, and
	// only an identical list is ignored.
	again := Config{V: 1, Version: 1, Devices: []Device{bat}}
	if r := byID(mustApply(t, m, ctx, again)); r[bat.ID].Status != "started" {
		t.Errorf("re-added: %+v", r)
	}
	if _, ok := m.Apply(ctx, again); ok {
		t.Error("identical config applied twice")
	}
}

func mustApply(t *testing.T, m *Manager, ctx context.Context, c Config) []Result {
	t.Helper()
	res, ok := m.Apply(ctx, c)
	if !ok {
		t.Fatalf("version %d not applied", c.Version)
	}
	return res
}

func TestParsePorts(t *testing.T) {
	p, err := ParsePorts(" RS485-3=/dev/ttyACM1, CAN-1=can1 ,")
	if err != nil || p["RS485-3"] != "/dev/ttyACM1" || p["CAN-1"] != "can1" || len(p) != 2 {
		t.Errorf("ParsePorts = %v, %v", p, err)
	}
	if _, err := ParsePorts("RS485-1"); err == nil {
		t.Error("entry without = accepted")
	}
}
