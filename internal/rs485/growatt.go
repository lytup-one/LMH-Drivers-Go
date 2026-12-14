package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Growatt inverters RS485 Modbus RTU, read side only.
//
// Source: "Growatt Inverter Modbus RTU Protocol II" V1.39 (2024-04-16). Every
// value is an input register (function 4); 32-bit values take two registers,
// HIGH word first. 9600 8N1, address 1. The document covers several families
// with their own register ranges; two are implemented:
//
// growatt_sph (Storage SPH, also the former MIX type), per cycle:
//
//	0..124     inverter state, PV1..8, output power, grid phases and
//	           frequency, energy, temperatures, faults
//	1000..1124 system work mode, battery charge / discharge power, voltage,
//	           SOC, power from / to the grid and to the load, battery
//	           temperature, energy counters, EPS output
//
// growatt_tlx (MIN TL-X / TL-XH, MOD TL3-XH), per cycle:
//
//	3000..3124 state, PV1..4, output power, grid phases and frequency, power
//	           from / to the grid and to the load, energy, temperatures, faults
//
// best effort (TL-XH with a battery): 3125..3249 battery voltage, current,
// SOC, temperature, charge / discharge power and energy, EPS output.
//
// The off-grid SPF series uses a different protocol and is not covered. The
// battery current of SPH is not in the map: it is derived from the charge /
// discharge power and the battery voltage. Left out: the power factor (its
// 0..20000 encoding is not explained) and the EPS output power (given in VA).
// Not yet run on a real inverter.
type growatt struct {
	c     *modbus.Client
	slave byte
	tlx   bool

	skipBattery bool
	pvSeen      [8]bool
}

func newGrowatt(c *modbus.Client, slave byte, tlx bool) *growatt {
	return &growatt{c: c, slave: slave, tlx: tlx}
}

func (g *growatt) in(start, n uint16) ([]uint16, error) { return g.c.ReadInput(g.slave, start, n) }

// The low byte of the TL-X state register (3000) and the SPH state (0).
var growattState = []string{"waiting", "normal", "off-grid", "fault", "flash"}

// growattWorkMode is the system work mode of SPH (1000) and the high byte of 3000.
var growattWorkMode = []string{"waiting", "self-test", "reserved", "system fault", "flash", "PV + battery online",
	"battery online", "PV offline", "battery offline", "normal"}

func (g *growatt) Poll(i *model.Inverter) error {
	if g.tlx {
		return g.pollTLX(i)
	}
	a, err := g.in(0, 125)
	if err != nil {
		return err
	}
	b, err := g.in(1000, 125)
	if err != nil {
		return err
	}
	v := func(n int) uint16 { return a[n] }
	u := func(n int) float64 { return u32be(v(n), v(n+1)) }
	w := func(n int) uint16 { return b[n-1000] }
	wu := func(n int) float64 { return u32be(w(n), w(n+1)) }
	nb := *i

	mode := int(w(1000))
	nb.StateCode = model.I(mode)
	if mode < len(growattWorkMode) {
		nb.State = growattWorkMode[mode]
	} else {
		nb.State = fmt.Sprintf("work mode %d", mode)
	}
	g.pv(&nb, func(n int) (float64, float64, float64) {
		base := 3 + 4*n
		return float64(v(base)), float64(v(base + 1)), u(base + 2)
	}, 8)
	nb.PVTotalOnly = true
	nb.PVPowerW = model.F(round(u(1)/10, 1))
	nb.OutputPowerW = model.F(round(u(35)/10, 1))
	growattGrid(&nb, v(37), func(n int) (uint16, uint16) { return v(38 + 4*n), v(39 + 4*n) })
	setTemp(&nb, "inverter", round(float64(s16(v(93)))/10, 1), true)
	setTemp(&nb, "IPM", round(float64(s16(v(94)))/10, 1), true)
	setTemp(&nb, "boost", round(float64(s16(v(95)))/10, 1), true)
	growattFaults(&nb, v(105), v(107), v(112), v(111))

	discharge, charge := round(wu(1009)/10, 1), round(wu(1011)/10, 1)
	nb.BatteryVoltageV = model.F(round(float64(w(1013))/10, 1))
	nb.BatterySOCPct = model.F(float64(w(1014)))
	nb.BatteryCurrentA = nil
	if bv := *nb.BatteryVoltageV; bv > 0 {
		nb.BatteryCurrentA = model.F(round((charge-discharge)/bv, 1))
	}
	nb.BatteryTempC = model.F(round(float64(s16(w(1040)))/10, 1))
	imp, exp := round(wu(1021)/10, 1), round(wu(1029)/10, 1)
	nb.GridPowerW = model.F(round(exp-imp, 1))
	nb.LoadPowerW = model.F(round(wu(1037)/10, 1))
	nb.BackupPhases = []model.ACPhase{{VoltageV: round(float64(w(1068))/10, 1), CurrentA: round(float64(w(1069))/10, 1)}}
	nb.LoadPct = model.F(float64(w(1080)))

	t := func(x float64) *float64 { return model.F(round(x/10, 1)) }
	var pvToday float64
	for n := 0; n < 8; n++ {
		pvToday += u(59 + 4*n)
	}
	nb.Today = &model.InverterEnergy{PVEnergyKWh: t(pvToday), GridImportKWh: t(wu(1044)), GridExportKWh: t(wu(1048)),
		BatteryDischargeKWh: t(wu(1052)), BatteryChargeKWh: t(wu(1056)), LoadEnergyKWh: t(wu(1060))}
	nb.Totals = &model.InverterEnergy{PVEnergyKWh: t(u(91)), GridImportKWh: t(wu(1046)), GridExportKWh: t(wu(1050)),
		BatteryDischargeKWh: t(wu(1054)), BatteryChargeKWh: t(wu(1058)), LoadEnergyKWh: t(wu(1062)),
		InverterHours: model.F(round(u(57)/2/3600, 1))}
	*i = nb
	return nil
}

func (g *growatt) pollTLX(i *model.Inverter) error {
	a, err := g.in(3000, 125)
	if err != nil {
		return err
	}
	v := func(n int) uint16 { return a[n-3000] }
	u := func(n int) float64 { return u32be(v(n), v(n+1)) }
	nb := *i
	st := v(3000)
	code := int(st & 0xFF)
	nb.StateCode = model.I(code)
	if code < len(growattState) {
		nb.State = growattState[code]
	} else {
		nb.State = fmt.Sprintf("state %d", code)
	}
	if m := int(st >> 8); m < len(growattWorkMode) && m != 0 {
		nb.State += " (" + growattWorkMode[m] + ")"
	}
	g.pv(&nb, func(n int) (float64, float64, float64) {
		base := 3003 + 4*n
		return float64(v(base)), float64(v(base + 1)), u(base + 2)
	}, 4)
	nb.PVTotalOnly = true
	nb.PVPowerW = model.F(round(u(3001)/10, 1))
	nb.OutputPowerW = model.F(round(u(3023)/10, 1))
	growattGrid(&nb, v(3025), func(n int) (uint16, uint16) { return v(3026 + 4*n), v(3027 + 4*n) })
	imp, exp := round(u(3041)/10, 1), round(u(3043)/10, 1)
	nb.GridPowerW = model.F(round(exp-imp, 1))
	nb.LoadPowerW = model.F(round(u(3045)/10, 1))
	setTemp(&nb, "inverter", round(float64(s16(v(3093)))/10, 1), true)
	setTemp(&nb, "IPM", round(float64(s16(v(3094)))/10, 1), true)
	setTemp(&nb, "boost", round(float64(s16(v(3095)))/10, 1), true)
	nb.BusVoltageV = model.F(round(float64(v(3092))/10, 1))
	growattFaults(&nb, v(3105), v(3107), v(3106), v(3108))

	t := func(x float64) *float64 { return model.F(round(x/10, 1)) }
	nb.Today = &model.InverterEnergy{PVEnergyKWh: t(u(3083)), GridImportKWh: t(u(3067)), GridExportKWh: t(u(3071)),
		LoadEnergyKWh: t(u(3075))}
	nb.Totals = &model.InverterEnergy{PVEnergyKWh: t(u(3053)), GridImportKWh: t(u(3069)), GridExportKWh: t(u(3073)),
		LoadEnergyKWh: t(u(3077)), InverterHours: model.F(round(u(3047)/2/3600, 1))}

	if !g.skipBattery {
		if b, err := g.in(3125, 125); err == nil {
			growattTLXBattery(&nb, b)
		} else if rejected(err) {
			g.skipBattery = true
		}
	}
	*i = nb
	return nil
}

// growattTLXBattery applies 3125..3249 when a battery is fitted (BDC).
func growattTLXBattery(i *model.Inverter, b []uint16) {
	v := func(n int) uint16 { return b[n-3125] }
	u := func(n int) float64 { return u32be(v(n), v(n+1)) }
	discharge, charge := u(3178), u(3180)
	if v(3169) == 0 && discharge == 0 && charge == 0 {
		return // no battery behind this inverter
	}
	i.BatteryVoltageV = model.F(round(float64(v(3169))/100, 2))
	cur := round(float64(v(3170))/10, 1)
	switch v(3166) >> 8 { // 1 = charging, 2 = discharging
	case 2:
		cur = -cur
	case 0:
		if discharge > charge {
			cur = -cur
		}
	}
	i.BatteryCurrentA = model.F(cur)
	i.BatterySOCPct = model.F(float64(v(3171)))
	i.BatteryTempC = model.F(round(float64(s16(v(3176)))/10, 1))
	t := func(x float64) *float64 { return model.F(round(x/10, 1)) }
	i.Today.BatteryDischargeKWh, i.Totals.BatteryDischargeKWh = t(u(3125)), t(u(3127))
	i.Today.BatteryChargeKWh, i.Totals.BatteryChargeKWh = t(u(3129)), t(u(3131))
	i.BackupPhases = []model.ACPhase{{VoltageV: round(float64(v(3146))/10, 1), CurrentA: round(float64(v(3147))/10, 1)}}
}

// pv sets the PV inputs from get(n) = (voltage 0.1 V, current 0.1 A, power
// 0.1 W); inputs 3.. only once they have reported something.
func (g *growatt) pv(i *model.Inverter, get func(n int) (float64, float64, float64), count int) {
	i.PV = nil
	for n := 0; n < count; n++ {
		v, a, p := get(n)
		if v != 0 || a != 0 {
			g.pvSeen[n] = true
		}
		if n < 2 || g.pvSeen[n] {
			i.PV = append(i.PV, model.PVInput{VoltageV: round(v/10, 1), CurrentA: round(a/10, 1), PowerW: round(p/10, 1)})
		}
	}
}

// growattGrid sets the grid frequency and phases from get(n) = (voltage,
// current); phases 2 and 3 only when they carry a voltage.
func growattGrid(i *model.Inverter, freq uint16, get func(n int) (uint16, uint16)) {
	i.GridFrequencyHz = model.F(round(float64(freq)/100, 2))
	i.GridPhases = nil
	for n := 0; n < 3; n++ {
		volts, amps := get(n)
		v := round(float64(volts)/10, 1)
		if n > 0 && v < 50 {
			continue
		}
		i.GridPhases = append(i.GridPhases, model.ACPhase{VoltageV: v, CurrentA: round(float64(amps)/10, 1)})
	}
	i.GridVoltageV, i.GridCurrentA = model.F(i.GridPhases[0].VoltageV), model.F(i.GridPhases[0].CurrentA)
}

func growattFaults(i *model.Inverter, faultMain, faultSub, warnMain, warnSub uint16) {
	i.FaultCodes, i.Faults = nil, nil
	if faultMain != 0 {
		i.FaultCodes = []int{int(faultMain)}
		i.Faults = append(i.Faults, fmt.Sprintf("fault %d (sub 0x%04X)", faultMain, faultSub))
	}
	if warnMain != 0 {
		i.Faults = append(i.Faults, fmt.Sprintf("warning %d (sub 0x%04X)", warnMain, warnSub))
	}
	i.FaultBitsRaw = fmt.Sprintf("%04x%04x%04x%04x", faultMain, faultSub, warnMain, warnSub)
}
