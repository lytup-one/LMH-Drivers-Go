// Package managed runs the devices the backend asks for ("managed mode").
//
// The backend publishes the full device list, retained, on lmh/<id>/config:
//
//	{"v":1,"version":7,"devices":[{"id":"<uuid>","type":"battery","name":"Battery 1","link":"rs485",
//	  "protocol":"pacemodbus","port":"/dev/ttyUSB4","baud":9600,"slave":1,"parity":"N","stop_bits":1}]}
//
// Apply makes the running drivers match the list: it stops devices that were
// removed or changed and starts new ones with the existing RS485 / CAN drivers
// and engine. Readings go to lmh/<id>/dev/<uuid>/state (not retained). The
// device kind is never inferred: "type" selects the battery or inverter
// driver list, as -device does on the command line. Apply returns one result
// per device for lmh/<id>/config/ack: "started", or "error" with a short
// reason the user sees.
package managed

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"lmhcan/internal/canbus"
	"lmhcan/internal/engine"
	"lmhcan/internal/model"
	"lmhcan/internal/protocol"
	"lmhcan/internal/publish"
	"lmhcan/internal/rs485"
	"lmhcan/internal/serialport"
)

// Device is one entry of the config.
type Device struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // inverter, battery, grid, generator, wind_turbine
	Name     string `json:"name"`
	Link     string `json:"link"` // rs485 or can
	Protocol string `json:"protocol"`
	Port     string `json:"port"` // label (RS485-1, CAN-1) or serial device path
	Baud     int    `json:"baud"` // CAN: bit rate
	Slave    *int   `json:"slave,omitempty"`
	Parity   string `json:"parity"`
	StopBits int    `json:"stop_bits"`
}

// Config is the payload of lmh/<id>/config.
type Config struct {
	V       int      `json:"v"`
	Version int64    `json:"version"`
	Devices []Device `json:"devices"`
}

// Result is one device in the ack.
type Result struct {
	ID     string `json:"id"`
	Status string `json:"status"` // started or error
	Error  string `json:"error,omitempty"`
}

// Manager runs the configured devices. Apply must not be called concurrently.
type Manager struct {
	Base  string            // topic base, "lmh/<id>"
	Pub   publish.Publisher // the agent's MQTT client
	Ports map[string]string // port label -> device path or CAN interface
	Log   *slog.Logger

	Interval, StaleAfter time.Duration // per device; default 1 s and 10 s

	// CANListenOnly sets CAN interfaces to listen-only mode: the LMH then never
	// acknowledges frames, so a BMS with no other device on its bus (e.g. no
	// inverter) cannot be read.
	CANListenOnly bool

	// Hardware access, replaced in tests.
	OpenSerial func(path string, c serialport.Config) (serialport.Port, error)
	OpenCAN    func(iface string) (canbus.Bus, error)
	// SetupCAN sets the interface's bit rate and listen-only mode and brings it up.
	SetupCAN func(iface string, bitrate int, listenOnly bool) error

	mu      sync.Mutex
	version int64
	applied []Device // device list of the last applied config
	running map[string]*runner
}

type runner struct {
	dev    Device
	where  string // resolved port path / interface
	cancel context.CancelFunc
	done   chan struct{}
}

// Version returns the last applied config version.
func (m *Manager) Version() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.version
}

// Apply makes the running devices match cfg. The retained config is delivered
// again on every reconnect: a config with the same device list as the one
// applied and a version not newer is ignored (ok is false, nothing to
// acknowledge). A different list is always applied, even with a lower
// version: the backend's numbering restarts when an LMH is removed from a
// project and added again.
func (m *Manager) Apply(ctx context.Context, cfg Config) (results []Result, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.applied != nil && cfg.Version <= m.version && sameList(cfg.Devices, m.applied) {
		return nil, false
	}
	m.version = cfg.Version
	m.applied = append([]Device{}, cfg.Devices...)
	if m.running == nil {
		m.running = map[string]*runner{}
	}
	want := map[string]Device{}
	for _, d := range cfg.Devices {
		want[d.ID] = d
	}
	// Stop what was removed or changed.
	for id, r := range m.running {
		if d, keep := want[id]; !keep || !same(d, r.dev) {
			m.stop(r)
			delete(m.running, id)
		}
	}
	for _, d := range cfg.Devices {
		if _, running := m.running[d.ID]; running {
			results = append(results, Result{ID: d.ID, Status: "started"})
			continue
		}
		if err := m.start(ctx, d); err != nil {
			m.Log.Warn("device not started", "device", d.Name, "id", d.ID, "err", err)
			results = append(results, Result{ID: d.ID, Status: "error", Error: err.Error()})
			continue
		}
		results = append(results, Result{ID: d.ID, Status: "started"})
	}
	m.Log.Info("config applied", "version", cfg.Version, "devices", len(cfg.Devices), "running", len(m.running))
	return results, true
}

// Stop stops every device.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, r := range m.running {
		m.stop(r)
		delete(m.running, id)
	}
}

func (m *Manager) stop(r *runner) {
	r.cancel()
	<-r.done
	m.Log.Info("device stopped", "device", r.dev.Name, "id", r.dev.ID)
}

func sameList(a, b []Device) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || !same(a[i], b[i]) {
			return false
		}
	}
	return true
}

func same(a, b Device) bool {
	sa, sb := 0, 0
	if a.Slave != nil {
		sa = *a.Slave
	}
	if b.Slave != nil {
		sb = *b.Slave
	}
	return a.Type == b.Type && a.Name == b.Name && a.Link == b.Link && a.Protocol == b.Protocol && a.Port == b.Port &&
		a.Baud == b.Baud && sa == sb && a.Parity == b.Parity && a.StopBits == b.StopBits
}

var (
	idRe   = regexp.MustCompile(`^[0-9a-fA-F-]{1,64}$`)
	pathRe = regexp.MustCompile(`^(/dev/tty(USB|ACM)[0-9]{1,3}|/dev/serial/by-(id|path)/[A-Za-z0-9_.:+-]{1,200})$`)
	canRe  = regexp.MustCompile(`^can[0-9]{1,2}$`)
)

// resolve turns a port label, serial path or CAN interface name into the
// device path / interface.
func (m *Manager) resolve(port string) (string, error) {
	if canRe.MatchString(port) {
		return port, nil
	}
	if strings.HasPrefix(port, "/") {
		if !pathRe.MatchString(port) {
			return "", fmt.Errorf("port %s is not a serial device path", port)
		}
		return port, nil
	}
	if p, ok := m.Ports[port]; ok && p != "" {
		return p, nil
	}
	return "", fmt.Errorf("port %s is not set up on this LMH", port)
}

func (m *Manager) start(ctx context.Context, d Device) error {
	if !idRe.MatchString(d.ID) {
		return fmt.Errorf("bad device id %q", d.ID)
	}
	if d.Type != "battery" && d.Type != "inverter" && d.Type != "generator" {
		return fmt.Errorf("this LMH has no %s drivers yet", strings.ReplaceAll(d.Type, "_", " "))
	}
	where, err := m.resolve(d.Port)
	if err != nil {
		return err
	}
	for _, r := range m.running {
		if r.where == where {
			return fmt.Errorf("%s is already used by %s (one device per port for now)", d.Port, r.dev.Name)
		}
	}
	interval, stale := m.Interval, m.StaleAfter
	if interval <= 0 {
		interval = time.Second
	}
	if stale <= 0 {
		stale = 10 * time.Second
	}
	dev := engine.Device{Name: d.Name, Topic: m.Base + "/dev/" + d.ID, Interval: interval, StaleAfter: stale}
	pub := stateOnly{m.Pub}
	dctx, cancel := context.WithCancel(ctx)
	r := &runner{dev: d, where: where, cancel: cancel, done: make(chan struct{})}

	switch d.Link {
	case "rs485":
		if d.Slave == nil || *d.Slave < 1 || *d.Slave > 247 {
			cancel()
			return fmt.Errorf("slave address must be 1 to 247")
		}
		line := serialport.Config{Baud: d.Baud, Parity: 'N', StopBits: 1}
		if d.Parity != "" {
			line.Parity = d.Parity[0]
		}
		if d.StopBits != 0 {
			line.StopBits = d.StopBits
		}
		if err := line.Validate(); err != nil {
			cancel()
			return err
		}
		var src engine.Source
		var openFor func(serialport.Port)
		switch d.Type {
		case "inverter":
			info, err := rs485.LookupInverter(d.Protocol)
			if err != nil {
				cancel()
				return fmt.Errorf("no inverter driver %q on this LMH", d.Protocol)
			}
			dev.Protocol = info.Name
			openFor = func(p serialport.Port) {
				src = &engine.InverterSource{PollFn: info.New(p, byte(*d.Slave)).Poll, State: model.Inverter{Device: d.Name, Protocol: info.Name}}
			}
		case "generator":
			info, err := rs485.LookupGenerator(d.Protocol)
			if err != nil {
				cancel()
				return fmt.Errorf("no generator driver %q on this LMH", d.Protocol)
			}
			dev.Protocol = info.Name
			openFor = func(p serialport.Port) {
				src = &engine.GeneratorSource{PollFn: info.New(p, byte(*d.Slave)).Poll, State: model.Generator{Device: d.Name, Protocol: info.Name}}
			}
		default:
			info, err := rs485.Lookup(d.Protocol)
			if err != nil {
				cancel()
				return fmt.Errorf("no RS485 battery driver %q on this LMH", d.Protocol)
			}
			dev.Protocol = info.Name
			openFor = func(p serialport.Port) {
				src = engine.NewBatterySource(info.New(p, byte(*d.Slave)).Poll, model.Battery{Device: d.Name, Protocol: info.Name})
			}
		}
		port, err := m.OpenSerial(where, line)
		if err != nil {
			cancel()
			return fmt.Errorf("cannot open %s: %v", d.Port, err)
		}
		openFor(port)
		go func() {
			defer close(r.done)
			defer port.Close()
			m.Log.Info("device started", "device", d.Name, "id", d.ID, "port", where, "protocol", dev.Protocol, "baud", d.Baud, "slave", *d.Slave)
			if err := engine.RunSource(dctx, src, dev, pub, m.Log); err != nil {
				m.Log.Error("device stopped with an error", "device", d.Name, "err", err)
			}
		}()

	case "can":
		if d.Type != "battery" {
			cancel()
			return fmt.Errorf("no CAN %s drivers on this LMH", d.Type)
		}
		info, err := protocol.Lookup(d.Protocol)
		if err != nil {
			cancel()
			return fmt.Errorf("no CAN battery driver %q on this LMH", d.Protocol)
		}
		if !canRe.MatchString(where) {
			cancel()
			return fmt.Errorf("%s is not a CAN interface", d.Port)
		}
		if d.Baud <= 0 || d.Baud > 1_000_000 {
			cancel()
			return fmt.Errorf("CAN bit rate %d is not valid", d.Baud)
		}
		if err := m.SetupCAN(where, d.Baud, m.CANListenOnly); err != nil {
			cancel()
			return fmt.Errorf("cannot set up %s at %d bit/s: %v", d.Port, d.Baud, err)
		}
		bus, err := m.OpenCAN(where)
		if err != nil {
			cancel()
			return fmt.Errorf("cannot open %s: %v", d.Port, err)
		}
		dev.Protocol = info.Name
		go func() {
			defer close(r.done)
			defer bus.Close()
			m.Log.Info("device started", "device", d.Name, "id", d.ID, "interface", where, "protocol", info.Name,
				"bitrate", d.Baud, "listen_only", m.CANListenOnly)
			if err := engine.Run(dctx, bus, info.New(), dev, pub, m.Log); err != nil {
				m.Log.Error("device stopped with an error", "device", d.Name, "err", err)
			}
		}()

	default:
		cancel()
		return fmt.Errorf("unknown connection %q", d.Link)
	}
	m.running[d.ID] = r
	return nil
}

// stateOnly forwards the engine's state messages unretained (a removed device
// must not leave a reading on the broker) and drops its status messages: the
// backend follows the readings themselves.
type stateOnly struct{ pub publish.Publisher }

func (s stateOnly) Publish(topic string, payload []byte, _ bool) error {
	if !strings.HasSuffix(topic, "/state") {
		return nil
	}
	return s.pub.Publish(topic, payload, false)
}

func (s stateOnly) Close() error { return nil }

// ParsePorts reads "RS485-3=/dev/ttyACM1,CAN-1=can1".
func ParsePorts(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("port map entry %q is not LABEL=device", kv)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}
