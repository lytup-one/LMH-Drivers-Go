package rs485

import (
	"fmt"
	"strings"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Solis hybrid inverter (S6-EH3P..., RHI-...) RS485 Modbus RTU, read side only.
//
// Source: the "Lytup Universal Energy Modbus Map" sheet for Solis plus the S6-EH3P
// manual. Everything is read with function 4 (input registers); the addresses
// are the documented 33xxx numbers used directly as 0-based wire addresses
// (the sheet gives them 0-based, in hex, and several rows are damaged by the
// spreadsheet turning hex into numbers, so every address used here was checked
// against its neighbours in that sheet). 32-bit values take two registers, HIGH
// word first. 9600 8N1, slave 1 unless changed on the inverter.
//
// Polled every cycle:
//
//	33049..33058  PV strings 1..4 voltage (0.1 V) / current (0.1 A), total DC power
//	33071..33096  DC bus, grid-port phases A/B/C voltage and current, active power,
//	              inverter temperature, grid frequency, working state
//	33116..33121  fault words 1..5 and the working-status word
//	33132..33156  battery voltage / current / direction, backup output, SOC, SOH,
//	              BMS limits, battery fault words, house and backup load, grid power
//
// Best effort (a block the inverter rejects is not asked again):
//
//	33029..33036  PV energy total / today
//	33161..33180  battery, grid and load energy counters (total / today)
//
// Once: 33000..33003 model number and versions, 33004..33019 serial number.
//
// The 33161.. counters are not in the supplied sheet (its rows there are
// damaged); their layout is the one from the Solis protocol, so treat them as
// unconfirmed until read on the inverter.
type solis struct {
	c     *modbus.Client
	slave byte

	skipPVEnergy, skipEnergy bool
	infoDone                 bool
	infoTries                int
	version, serial          string
	model                    *int
	pvSeen                   [4]bool
}

func newSolis(c *modbus.Client, slave byte) *solis { return &solis{c: c, slave: slave} }

func (s *solis) in(start, n uint16) ([]uint16, error) { return s.c.ReadInput(s.slave, start, n) }

// 33095. Only the first four values are in the sheet's vocabulary; anything
// else is a protection / fault state and is reported by its code.
var solisState = []string{"waiting", "open loop", "soft start", "generating"}

// Bit names of the five fault words (33116..33120). They come from the sheet's
// list of fault entries, which runs in bit order from the first word onwards;
// that bit-for-bit reading of the list is an assumption until a fault is seen.
var solisFaultBits = [5][16]string{
	{"grid", "grid over voltage", "grid under voltage", "grid over frequency", "grid under frequency", "unbalanced grid",
		"grid frequency jitter", "over grid impedance", "grid current tracking error", "meter communication fail", "fail-safe"},
	{"backup over-voltage", "backup overload"},
	{"battery not connected", "battery over-voltage detected", "battery under-voltage detected"},
	{"DC over-voltage", "DC bus over-voltage", "DC bus unbalanced voltage", "DC bus under-voltage", "DC bus unbalanced voltage 2",
		"DC over-current circuit A", "DC over-current circuit B", "DC input interference", "grid over-current", "IGBT over-current",
		"grid interference 02", "AFCI self-detection protection", "AFCI fault", "grid current sampling error"},
	{"grid interference", "over DC component", "over-temperature protection", "relay check protection", "under-temperature protection",
		"PV insulation fault", "12 V under-voltage protection", "leakage current protection", "leakage current self-check protection",
		"DSP initializing protection", "DSP_B protection", "battery over-voltage hardware fault", "LLC hardware over-current",
		"grid transient over-current", "CAN communication fail", "DSP communication fail"},
}

// Bit names of the working-status word (33121). What a set "load / grid /
// battery status" bit means is not described in the sheet.
var solisStatusBits = []string{"normal operation", "initializing", "controlled turning off", "fault turning off", "stand-by",
	"limited operation (temperature, frequency)", "limited operation (external)", "backup overload", "load status",
	"grid status", "battery status", "grid surge (warning)", "fan fault (warning)"}

func (s *solis) Poll(i *model.Inverter) error {
	pv, err := s.in(33049, 10)
	if err != nil {
		return err
	}
	ac, err := s.in(33071, 26)
	if err != nil {
		return err
	}
	bat, err := s.in(33132, 25)
	if err != nil {
		return err
	}
	nb := *i
	s.decodePV(pv, &nb)
	decodeSolisAC(ac, &nb)
	decodeSolisBattery(bat, &nb)
	// The rest is best effort: a missed reply keeps the previous values.
	if r, err := s.in(33116, 6); err == nil {
		decodeSolisFaults(r, bat, &nb)
	}
	nb.Today, nb.Totals = cloneEnergy(i.Today), cloneEnergy(i.Totals)
	if !s.skipPVEnergy {
		if r, err := s.in(33029, 8); err == nil {
			s.energy(&nb).pv(r)
		} else if rejected(err) {
			s.skipPVEnergy = true
		}
	}
	if !s.skipEnergy {
		if r, err := s.in(33161, 20); err == nil {
			s.energy(&nb).counters(r)
		} else if rejected(err) {
			s.skipEnergy = true
		}
	}
	if !s.infoDone && s.infoTries < 3 {
		s.infoTries++
		s.readInfo()
	}
	nb.Version, nb.SerialNo, nb.ModelCode = s.version, s.serial, s.model
	*i = nb
	return nil
}

func (s *solis) readInfo() {
	r, err := s.in(33000, 4)
	if err != nil {
		return
	}
	s.model = model.I(int(r[0]))
	s.version = fmt.Sprintf("dsp 0x%04X, hmi 0x%04X, protocol 0x%04X", r[1], r[2], r[3])
	if sn, err := s.in(33004, 16); err == nil {
		s.serial = solisString(sn)
	}
	s.infoDone = true
}

// solisString reads ASCII from both bytes of every register, skipping padding,
// so it works whether the serial number is one or two characters per register.
func solisString(regs []uint16) string {
	var sb strings.Builder
	for _, r := range regs {
		for _, c := range []byte{byte(r >> 8), byte(r)} {
			if c >= 0x20 && c < 0x7f {
				sb.WriteByte(c)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func u32be(hi, lo uint16) float64 { return float64(uint32(hi)<<16 | uint32(lo)) }
func s32be(hi, lo uint16) float64 { return float64(int32(uint32(hi)<<16 | uint32(lo))) }

func cloneEnergy(e *model.InverterEnergy) *model.InverterEnergy {
	if e == nil {
		return &model.InverterEnergy{}
	}
	c := *e
	return &c
}

// decodePV applies 33049..33058. Strings 1 and 2 are always shown; 3 and 4 only
// once they have reported something, so a two-input model has no empty entries.
func (s *solis) decodePV(r []uint16, i *model.Inverter) {
	i.PV = nil
	for n := 0; n < 4; n++ {
		v, a := round(float64(r[2*n])/10, 1), round(float64(r[2*n+1])/10, 1)
		if v != 0 || a != 0 {
			s.pvSeen[n] = true
		}
		if n < 2 || s.pvSeen[n] {
			i.PV = append(i.PV, model.PVInput{VoltageV: v, CurrentA: a, PowerW: round(v*a, 0)})
		}
	}
}

// decodeSolisAC applies 33071..33096.
func decodeSolisAC(r []uint16, i *model.Inverter) {
	v := func(addr int) uint16 { return r[addr-33071] }
	i.BusVoltageV = model.F(round(float64(v(33071))/10, 1))
	i.GridPhases = nil
	for n := 0; n < 3; n++ {
		i.GridPhases = append(i.GridPhases, model.ACPhase{
			VoltageV: round(float64(v(33073+n))/10, 1), CurrentA: round(float64(v(33076+n))/10, 1)})
	}
	i.GridVoltageV, i.GridCurrentA = model.F(i.GridPhases[0].VoltageV), model.F(i.GridPhases[0].CurrentA)
	i.OutputPowerW = model.F(s32be(v(33079), v(33080)))
	if t := v(33093); t != 0 {
		setTemp(i, "inverter", round(float64(s16(t))/10, 1), true)
	} else {
		setTemp(i, "inverter", 0, false)
	}
	i.GridFrequencyHz = model.F(round(float64(v(33094))/100, 2))
	code := int(v(33095))
	i.StateCode = model.I(code)
	if code < len(solisState) {
		i.State = solisState[code]
	} else {
		i.State = fmt.Sprintf("fault or protection (0x%04X)", code)
	}
	i.BatteryTempC = nil // only a lead-acid battery wired to the inverter reports one
	if t := v(33096); t != 0 {
		i.BatteryTempC = model.F(round(float64(s16(t))/10, 1))
	}
}

// decodeSolisBattery applies 33132..33156.
func decodeSolisBattery(r []uint16, i *model.Inverter) {
	v := func(addr int) uint16 { return r[addr-33132] }
	i.BatteryVoltageV = model.F(round(float64(v(33133))/10, 1))
	cur := round(float64(v(33134))/10, 1)
	if v(33135) == 1 { // 0 = charging, 1 = discharging; the model counts charging as positive
		cur = -cur
	}
	i.BatteryCurrentA = model.F(cur)
	i.BatterySOCPct = model.F(float64(v(33139)))
	i.BatterySOHPct = model.F(float64(v(33140)))
	i.BMSChargeLimitA, i.BMSDischargeLimitA = nil, nil
	if v(33143) != 0 || v(33144) != 0 { // both zero: no BMS is talking to the inverter
		i.BMSChargeLimitA = model.F(round(float64(v(33143))/10, 1))
		i.BMSDischargeLimitA = model.F(round(float64(v(33144))/10, 1))
	}
	i.LoadPowerW = model.F(float64(v(33147)))
	i.BackupLoadPowerW = model.F(float64(v(33148)))
	i.GridPowerW = model.F(s32be(v(33151), v(33152)))

	// Backup voltage is 0.1 V in the protocol, but the sheet lists 0.01 V; take
	// whichever gives a mains-like number.
	raw := []uint16{v(33137), v(33153), v(33155)}
	div := 10.0
	for _, x := range raw {
		if x > 6000 {
			div = 100
		}
	}
	i.BackupPhases = []model.ACPhase{
		{VoltageV: round(float64(raw[0])/div, 1), CurrentA: round(float64(v(33138))/10, 1)},
		{VoltageV: round(float64(raw[1])/div, 1), CurrentA: round(float64(v(33154))/10, 1)},
		{VoltageV: round(float64(raw[2])/div, 1), CurrentA: round(float64(v(33156))/10, 1)},
	}
}

// decodeSolisFaults applies 33116..33121 (r) and the two battery fault words 33145, 33146 (bat).
func decodeSolisFaults(r, bat []uint16, i *model.Inverter) {
	i.FaultCodes, i.Faults, i.StatusFlags = nil, nil, nil
	for w := 0; w < 5; w++ {
		for b := 0; b < 16; b++ {
			if r[w]&(1<<b) == 0 {
				continue
			}
			if n := solisFaultBits[w][b]; n != "" {
				i.Faults = append(i.Faults, n)
			} else {
				i.Faults = append(i.Faults, fmt.Sprintf("fault word %d bit %d", w+1, b))
			}
		}
	}
	for n, w := range bat[33145-33132 : 33147-33132] {
		if w != 0 {
			i.Faults = append(i.Faults, fmt.Sprintf("battery fault word %d = 0x%04X", n+1, w))
		}
	}
	i.FaultBitsRaw = fmt.Sprintf("%04x%04x%04x%04x%04x", r[0], r[1], r[2], r[3], r[4])
	for b, n := range solisStatusBits {
		if r[5]&(1<<b) != 0 {
			i.StatusFlags = append(i.StatusFlags, n)
		}
	}
}

type solisEnergy struct{ i *model.Inverter }

func (s *solis) energy(i *model.Inverter) solisEnergy { return solisEnergy{i} }

// pv applies 33029..33036: total energy (2 registers, kWh) and today (0.1 kWh).
func (e solisEnergy) pv(r []uint16) {
	e.i.Totals.PVEnergyKWh = model.F(u32be(r[0], r[1]))
	e.i.Today.PVEnergyKWh = model.F(round(float64(r[6])/10, 1))
}

// counters applies 33161..33180: for battery charge, discharge, grid import,
// grid export and load, a total (2 registers, kWh), today and yesterday (0.1 kWh).
func (e solisEnergy) counters(r []uint16) {
	total := func(n int) *float64 { return model.F(u32be(r[4*n], r[4*n+1])) }
	today := func(n int) *float64 { return model.F(round(float64(r[4*n+2])/10, 1)) }
	t, d := e.i.Totals, e.i.Today
	t.BatteryChargeKWh, d.BatteryChargeKWh = total(0), today(0)
	t.BatteryDischargeKWh, d.BatteryDischargeKWh = total(1), today(1)
	t.GridImportKWh, d.GridImportKWh = total(2), today(2)
	t.GridExportKWh, d.GridExportKWh = total(3), today(3)
	t.LoadEnergyKWh, d.LoadEnergyKWh = total(4), today(4)
}
