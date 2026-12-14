package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Must PH1800 / PV1800 / PH3000 family (and their rebrands) RS485 Modbus RTU,
// read side only.
//
// Source: "PH/PV RS485 Modbus RTU communication protocol" 1.43 (2017-03-13).
// The document does not name the function code; the read-only registers are
// read here with function 3, addresses used as written (25201 on the wire is
// 25201). Accumulated energies are two registers: high x 1000 kWh + low x
// 0.1 kWh. The document gives no line settings: 9600 8N1 is the default here;
// set the baud the inverter shows.
//
// Polled every cycle: 25201..25274 inverter (work state, battery, inverter
// output, grid, load, powers, frequencies, temperatures, relays, accumulated
// energy, error and warning words, battery power and current).
//
// Best effort: 15201..15221 the PV charger of PV1800 models (PV voltage,
// charger current and power, temperatures, accumulated PV energy); a model
// without a charger rejects it and is not asked again.
//
// Not in the map: battery SOC (nil). Not stated: the signs of battery power /
// current and grid power; they are reported as the inverter gives them,
// battery current positive taken as charging. Not yet run on a real inverter.
type must struct {
	c     *modbus.Client
	slave byte

	skipCharger bool
}

func newMust(c *modbus.Client, slave byte) *must { return &must{c: c, slave: slave} }

var mustState = []string{"power on", "self test", "off-grid", "grid-tie", "bypass", "stop"}

var mustErr1 = []string{"fan locked while off", "transformer over-temperature", "battery voltage too high", "battery voltage too low",
	"output short circuit", "output voltage high", "overload time-out", "bus voltage too high", "bus soft start failed",
	"main relay failed", "output voltage sensor error", "grid voltage sensor error", "output current sensor error",
	"grid current sensor error", "load current sensor error", "grid over-current"}

var mustErr2 = []string{"radiator over-temperature", "solar charger battery voltage class error", "solar charger current sensor error",
	"solar charger current uncontrollable", "grid voltage low", "grid voltage high", "grid under-frequency", "grid over-frequency",
	"over-current protection", "bus voltage too low", "soft start failed", "DC voltage on AC output", "battery connection open",
	"control current sensor error", "output voltage too low"}

var mustWarn1 = []string{"fan locked while on", "fan 2 locked while on", "battery over-charged", "low battery", "overload",
	"output power derating", "solar charger stopped: low battery", "solar charger stopped: high PV voltage",
	"solar charger stopped: overload", "solar charger over-temperature", "PV charger communication error"}

var mustChargerErr = []string{"charger hardware protection", "charger over-current", "charger current sensor error",
	"charger over-temperature", "PV voltage too high", "PV voltage too low"}

func mustBits(w uint16, names []string, prefix string) []string {
	var out []string
	for b := 0; b < 16; b++ {
		if w&(1<<b) == 0 {
			continue
		}
		if b < len(names) && names[b] != "" {
			out = append(out, names[b])
		} else {
			out = append(out, fmt.Sprintf("%s bit %d", prefix, b))
		}
	}
	return out
}

func (m *must) Poll(i *model.Inverter) error {
	r, err := m.c.ReadHolding(m.slave, 25201, 74)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a-25201] }
	sv := func(a int) float64 { return float64(s16(v(a))) }
	acc := func(a int) *float64 { return model.F(round(float64(v(a))*1000+float64(v(a+1))/10, 1)) }
	nb := *i
	code := int(v(25201))
	nb.StateCode = model.I(code)
	if code < len(mustState) {
		nb.State = mustState[code]
	} else {
		nb.State = fmt.Sprintf("state %d", code)
	}
	nb.BatteryVoltageV = model.F(round(float64(v(25205))/10, 1))
	nb.OutputVoltageV = model.F(round(float64(v(25206))/10, 1))
	nb.GridVoltageV = model.F(round(float64(v(25207))/10, 1))
	nb.BusVoltageV = model.F(round(float64(v(25208))/10, 1))
	nb.OutputCurrentA = model.F(round(float64(v(25210))/10, 1))
	nb.GridCurrentA = model.F(round(float64(v(25211))/10, 1))
	nb.LoadCurrentA = model.F(round(float64(v(25212))/10, 1))
	nb.OutputPowerW = model.F(sv(25213))
	nb.GridPowerW = model.F(sv(25214))
	nb.LoadPowerW = model.F(sv(25215))
	nb.LoadPct = model.F(float64(v(25216)))
	nb.LoadApparentVA = model.F(float64(v(25219)))
	nb.OutputFreqHz = model.F(round(float64(v(25225))/100, 2))
	nb.GridFrequencyHz = model.F(round(float64(v(25226))/100, 2))
	setTemp(&nb, "AC radiator", sv(25233), true)
	setTemp(&nb, "transformer", sv(25234), true)
	setTemp(&nb, "DC radiator", sv(25235), true)
	nb.BatteryCurrentA = model.F(sv(25274))
	nb.BatteryPowerW = model.F(sv(25273)) // replaced by voltage x current in Finish

	nb.Totals = &model.InverterEnergy{
		BatteryChargeKWh: acc(25245), BatteryDischargeKWh: acc(25247),
		GridImportKWh: acc(25249), GridExportKWh: acc(25251), LoadEnergyKWh: acc(25253),
		MainsChargeEnergyKWh: acc(25259),
	}
	nb.Faults = append(mustBits(v(25261), mustErr1, "error 1"), mustBits(v(25262), mustErr2, "error 2")...)
	nb.Faults = append(nb.Faults, mustBits(v(25263), nil, "error 3")...)
	nb.Faults = append(nb.Faults, mustBits(v(25265), mustWarn1, "warning 1")...)
	nb.Faults = append(nb.Faults, mustBits(v(25266), nil, "warning 2")...)
	nb.FaultBitsRaw = fmt.Sprintf("%04x%04x%04x%04x%04x", v(25261), v(25262), v(25263), v(25265), v(25266))
	nb.SerialNo = fmt.Sprintf("%d-%d", v(25269), v(25270))
	nb.Version = fmt.Sprintf("hw %d, sw %d", v(25271), v(25272))

	nb.PV, nb.PVChargeCurrentA = nil, nil
	if !m.skipCharger {
		if c, err := m.c.ReadHolding(m.slave, 15201, 21); err == nil {
			m.charger(c, &nb)
		} else if rejected(err) {
			m.skipCharger = true
		}
	}
	*i = nb
	return nil
}

// charger applies 15201..15221: the PV charger of PV1800 models.
func (m *must) charger(c []uint16, i *model.Inverter) {
	v := func(a int) uint16 { return c[a-15201] }
	pvV := round(float64(v(15205))/10, 1)
	amps := round(float64(v(15207))/10, 1)
	power := float64(v(15208))
	// The charger reports PV voltage and its own output (battery side) current
	// and power; the PV input current is not given, so it is derived.
	pvA := 0.0
	if pvV > 0 {
		pvA = round(power/pvV, 1)
	}
	i.PV = []model.PVInput{{VoltageV: pvV, CurrentA: pvA, PowerW: power}}
	i.PVChargeCurrentA = model.F(amps)
	i.ChargeState = map[uint16]string{0: "stopped", 1: "absorb", 2: "float"}[v(15203)]
	setTemp(i, "charger radiator", float64(s16(v(15209))), true)
	i.Totals.PVEnergyKWh = model.F(round(float64(v(15217))*1000+float64(v(15218))/10, 1))
	i.Faults = append(i.Faults, mustBits(v(15213), mustChargerErr, "charger error")...)
}
