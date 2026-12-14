package rs485

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
	"lmhcan/internal/protocol"
	"lmhcan/internal/serialport"
)

// InverterPoller reads one complete set of values from an inverter into i. It
// returns an error when the inverter did not answer or answered badly.
type InverterPoller interface {
	Poll(i *model.Inverter) error
}

// InverterInfo describes one registered RS485 inverter protocol.
type InverterInfo struct {
	Name         string
	Level        protocol.Level
	Note         string
	DefaultBaud  int
	DefaultSlave int
	New          func(p serialport.Port, slave byte) InverterPoller
}

var inverters = []InverterInfo{
	{Name: "srne", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "SRNE energy storage inverter Modbus protocol V1.7 (also the HFP / HF series): battery, PV, grid, output, load, temperatures, faults, energy statistics; from the vendor document, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newSRNE(&modbus.Client{P: p}, slave) }},
	{Name: "solis", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Solis hybrid inverters (S6-EH3P, RHI): input registers 33xxx read with function 4; PV strings, three-phase grid port and backup, battery, BMS limits, grid and load power, faults, energy counters; from the supplied register map and manual, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newSolis(&modbus.Client{P: p}, slave) }},
	{Name: "deye", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Deye hybrid (SUN-xK-SG04LP3, three-phase low-voltage battery), function 3: PV1/PV2, battery, grid and load power, energy counters, temperatures, state; from the Solarman / Home Assistant register list, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newDeye(&modbus.Client{P: p}, slave) }},
	{Name: "huawei", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Huawei SUN2000, function 3: PV strings, AC phases, power, frequency, temperature, state, energy; DTSU666 meter and LUNA2000 battery when present (no battery voltage / current in the map); from a published register guide, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newHuawei(&modbus.Client{P: p}, slave) }},
	{Name: "sofar", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Sofar storage inverter (ME3000SP type), function 3, 0x0200..0x0245: grid phases, battery, feed-in, load, generation, EPS, energy, faults by name; signs taken from the register names; from the 2017 protocol, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newSofar(&modbus.Client{P: p}, slave) }},
	{Name: "goodwe", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 247,
		Note: "GoodWe grid-tie (0x0200 map, e.g. DT / SDT), function 3: PV1/PV2, grid phases, feed-in power, state, temperature, energy; no battery; from the V1.5 register map, not yet run on a real inverter",
		New: func(p serialport.Port, slave byte) InverterPoller {
			return newGoodwe(&modbus.Client{P: p}, slave, false)
		}},
	{Name: "goodwe_mt", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 247,
		Note: "GoodWe MT series grid-tie (0x0300 map), function 3: PV1..4, grid phases, feed-in power, work mode, temperature, bus voltage, energy; no battery; from the V1.5 register map, not yet run on a real inverter",
		New: func(p serialport.Port, slave byte) InverterPoller {
			return newGoodwe(&modbus.Client{P: p}, slave, true)
		}},
	{Name: "solax", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Solax X1 / X3-Hybrid-G4, function 4: grid (first phase), PV1/PV2, battery, BMS limits, run mode, EPS, faults, energy and meter counters; from protocol V3.32, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newSolax(&modbus.Client{P: p}, slave) }},
	{Name: "must", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Must PH1800 / PV1800 / PH3000 family, function 3, 25201..25274 (+ PV charger 15201.. on PV1800): battery, output, grid, load, powers, temperatures, accumulated energy, errors and warnings by name; no SOC in the map; from protocol 1.43, not yet run on a real inverter",
		New:  func(p serialport.Port, slave byte) InverterPoller { return newMust(&modbus.Client{P: p}, slave) }},
	{Name: "growatt_sph", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Growatt SPH storage (and former MIX), function 4, 0..124 and 1000..1124: PV1..8, grid phases, battery, grid import / export, load, EPS, energy, faults; from Protocol II V1.39, not yet run on a real inverter",
		New: func(p serialport.Port, slave byte) InverterPoller {
			return newGrowatt(&modbus.Client{P: p}, slave, false)
		}},
	{Name: "growatt_tlx", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Growatt MIN TL-X / TL-XH and MOD TL3-XH, function 4, 3000..3124 (+ battery 3125..3249 on XH): PV1..4, grid phases, import / export, load, energy, faults; from Protocol II V1.39, not yet run on a real inverter",
		New: func(p serialport.Port, slave byte) InverterPoller {
			return newGrowatt(&modbus.Client{P: p}, slave, true)
		}},
}

// LookupInverter finds an RS485 inverter protocol by name.
func LookupInverter(name string) (InverterInfo, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, i := range inverters {
		if i.Name == n {
			return i, nil
		}
	}
	names := make([]string, 0, len(inverters))
	for _, i := range inverters {
		names = append(names, i.Name)
	}
	sort.Strings(names)
	return InverterInfo{}, fmt.Errorf("unknown RS485 inverter protocol %q (known: %s)", name, strings.Join(names, ", "))
}

// AllInverters returns every RS485 inverter protocol in display order.
func AllInverters() []InverterInfo { return append([]InverterInfo(nil), inverters...) }

// CheckDevice checks that protocol name belongs to the given device kind
// ("battery", "inverter" or "generator"). The kind is never inferred: it must
// be given, and the protocol is looked up only in that kind's own list.
func CheckDevice(device, name string) error {
	kind := strings.ToLower(strings.TrimSpace(device))
	// otherKind names the kind whose list does have the protocol, for the error message.
	otherKind := func() string {
		if b, _ := Lookup(name); b.Name != "" && kind != "battery" {
			return "battery"
		}
		if _, err := LookupInverter(name); err == nil && kind != "inverter" {
			return "inverter"
		}
		if _, err := LookupGenerator(name); err == nil && kind != "generator" {
			return "generator"
		}
		return ""
	}
	var err error
	switch kind {
	case "battery":
		b, berr := Lookup(name)
		if b.Name != "" || berr == nil { // an unsupported protocol still has a name; poll reports it
			return nil
		}
		err = berr
	case "inverter":
		_, err = LookupInverter(name)
	case "generator":
		_, err = LookupGenerator(name)
	case "":
		return errors.New("-device is required: battery, inverter or generator")
	default:
		return fmt.Errorf("unknown device %q (use battery, inverter or generator)", device)
	}
	if err != nil {
		if k := otherKind(); k != "" {
			return fmt.Errorf("%q is a %s protocol, not a %s one: use -device %s", name, k, kind, k)
		}
	}
	return err
}
