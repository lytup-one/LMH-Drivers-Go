package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Deye hybrid inverter (SUN-xK-SG04LP3, three-phase low-voltage battery)
// RS485 Modbus RTU, read side only.
//
// Source: the deye_hybrid.yaml register list of the Solarman add-on for Home
// Assistant (2022-11), taken from Deye's "Modbus RTU three phase energy
// storage" protocol and checked by its authors on a SUN-8K-SG04LP3-EU. All
// reads are function 3; addresses are used as written. Signed values are
// 16-bit two's complement; 32-bit values take two registers, LOW word first.
// Temperatures are (raw - 1000) x 0.1 degC. 9600 8N1, slave 1.
//
// Polled every cycle:
//
//	0x01F4..0x01F5  running state
//	0x0204..0x0217  energy counters (battery, grid bought / sold, load, PV)
//	0x021C..0x021D  DC and AC temperatures
//	0x024A..0x024F  battery temperature, voltage, SOC, power, current
//	0x0256..0x025F  grid voltage L1..L3, internal CT power
//	0x0271..0x027C  grid power, inverter current and power per phase
//	0x0284..0x028D  load voltage and power per phase, total load
//	0x02A0..0x02A7  PV1 / PV2 power, voltage, current
//
// Best effort: 0x0229..0x022E alert words. Once: 0x0003..0x0007 serial.
//
// Signs follow Deye's convention: battery power and current are positive
// while DISCHARGING (negated here: the model counts charging as positive);
// grid power is positive while BUYING (negated: the model counts export as
// positive). Not yet run on a real inverter.
type deye struct {
	c     *modbus.Client
	slave byte

	skipAlerts bool
	serialDone bool
	serial     string
}

func newDeye(c *modbus.Client, slave byte) *deye { return &deye{c: c, slave: slave} }

func (d *deye) read(start, n uint16) ([]uint16, error) { return d.c.ReadHolding(d.slave, start, n) }

var deyeState = []string{"stand-by", "self-checking", "normal", "fault"}

func (d *deye) Poll(i *model.Inverter) error {
	blocks := []struct{ start, n uint16 }{
		{0x01F4, 2}, {0x0204, 20}, {0x021C, 2}, {0x024A, 6}, {0x0256, 10}, {0x0271, 12}, {0x0284, 10}, {0x02A0, 8},
	}
	regs := map[uint16]uint16{}
	for _, b := range blocks {
		r, err := d.read(b.start, b.n)
		if err != nil {
			return err
		}
		for k, v := range r {
			regs[b.start+uint16(k)] = v
		}
	}
	v := func(a uint16) uint16 { return regs[a] }
	sv := func(a uint16) float64 { return float64(s16(v(a))) }
	lo32 := func(a uint16) float64 { return u32(v(a), v(a+1)) }
	deyeTemp := func(a uint16) float64 { return round((float64(v(a))-1000)/10, 1) }

	nb := *i
	code := int(v(0x01F4))
	nb.StateCode = model.I(code)
	if code < len(deyeState) {
		nb.State = deyeState[code]
	} else {
		nb.State = fmt.Sprintf("state %d", code)
	}

	nb.BatteryTempC = model.F(deyeTemp(0x024A))
	nb.BatteryVoltageV = model.F(round(float64(v(0x024B))/100, 2))
	nb.BatterySOCPct = model.F(float64(v(0x024C)))
	nb.BatteryCurrentA = model.F(round(-sv(0x024F)/100, 2))

	nb.PV = []model.PVInput{
		{VoltageV: round(float64(v(0x02A4))/10, 1), CurrentA: round(float64(v(0x02A5))/10, 1), PowerW: float64(v(0x02A0))},
		{VoltageV: round(float64(v(0x02A6))/10, 1), CurrentA: round(float64(v(0x02A7))/10, 1), PowerW: float64(v(0x02A1))},
	}

	// The map has grid voltages without grid currents, inverter currents without
	// a voltage, and load voltages without currents: only phase L1 is reported
	// for each (per-phase entries would need the missing halves).
	nb.GridVoltageV = model.F(round(float64(v(0x0256))/10, 1))
	nb.GridPowerW = model.F(-sv(0x0271))
	nb.OutputCurrentA = model.F(round(sv(0x0276)/100, 2))
	nb.OutputPowerW = model.F(sv(0x0279) + sv(0x027A) + sv(0x027B))
	nb.OutputVoltageV = model.F(round(float64(v(0x0284))/10, 1))
	nb.LoadPowerW = model.F(float64(v(0x028D)))

	setTemp(&nb, "dc", deyeTemp(0x021C), true)
	setTemp(&nb, "ac", deyeTemp(0x021D), true)

	nb.Today, nb.Totals = &model.InverterEnergy{}, &model.InverterEnergy{}
	tenth := func(x float64) *float64 { return model.F(round(x/10, 1)) }
	nb.Totals.BatteryChargeKWh = tenth(lo32(0x0204))
	nb.Totals.BatteryDischargeKWh = tenth(lo32(0x0206))
	nb.Today.GridImportKWh = tenth(float64(v(0x0208)))
	nb.Today.GridExportKWh = tenth(float64(v(0x0209)))
	nb.Totals.GridImportKWh = tenth(lo32(0x020A))
	nb.Totals.GridExportKWh = tenth(lo32(0x020C))
	nb.Today.LoadEnergyKWh = tenth(float64(v(0x020E)))
	nb.Totals.LoadEnergyKWh = tenth(lo32(0x020F))
	nb.Today.PVEnergyKWh = tenth(float64(v(0x0211)))
	nb.Totals.PVEnergyKWh = tenth(lo32(0x0216))

	if !d.skipAlerts {
		if r, err := d.read(0x0229, 6); err == nil {
			nb.FaultBitsRaw = fmt.Sprintf("%04x%04x%04x%04x%04x%04x", r[0], r[1], r[2], r[3], r[4], r[5])
		} else if rejected(err) {
			d.skipAlerts = true
		}
	}
	if !d.serialDone {
		if r, err := d.read(0x0003, 5); err == nil {
			d.serial, d.serialDone = asciiRegs(r), true
		} else if rejected(err) {
			d.serialDone = true
		}
	}
	nb.SerialNo = d.serial
	*i = nb
	return nil
}
