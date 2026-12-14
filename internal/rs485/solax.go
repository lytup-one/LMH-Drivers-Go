package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Solax X1 / X3-Hybrid-G4 RS485 Modbus RTU, read side only.
//
// Source: "Solax Power Energy Storage Inverter MODBUS RTU Communication
// protocols" V3.32. Real-time values are input registers (function 4); the
// serial number is a holding register (function 3). 32-bit values take two
// registers, LOW word first. 9600 8N1 (settable), slave 1.
//
// Polled every cycle (function 4):
//
//	0x0000..0x0027  grid voltage / current / power and frequency, PV1 / PV2,
//	                run mode, battery voltage / current / power / temperature,
//	                charge state, grid status, SOC, MPPT count, BMS limits
//
// Best effort (function 4):
//
//	0x0040..0x0054  fault words, off-grid (EPS) output, energy to the grid
//	0x0088..0x009B  on / off-grid run time, EPS yield, battery charge energy,
//	                meter energy
//	0x00BA..0x00BF  battery highest / lowest temperature and cell voltage,
//	                BMS SOC and SOH
//
// Once (function 3): 0x0000..0x0006 serial number.
//
// The document lists the grid port of the X1 (single phase) only; on an X3
// this is the first phase. Signs are not stated: the battery registers are
// named "..._Charge1", so positive is taken as charging, and the grid power
// sign is reported as the inverter gives it (positive = feeding the grid
// assumed). Not yet run on a real inverter.
type solax struct {
	c     *modbus.Client
	slave byte

	skipStatus, skipHistory, skipCells bool
	serialDone                         bool
	serial                             string
}

func newSolax(c *modbus.Client, slave byte) *solax { return &solax{c: c, slave: slave} }

func (s *solax) in(start, n uint16) ([]uint16, error) { return s.c.ReadInput(s.slave, start, n) }

var solaxRunMode = map[int]string{
	0: "waiting", 1: "checking", 2: "normal", 3: "fault", 4: "permanent fault", 5: "update",
	6: "off-grid waiting", 7: "off-grid", 8: "self testing", 9: "idle", 10: "standby",
	20: "normal (R)", 21: "normal (TOU-S)", 22: "normal (TOU-C)", 23: "normal (TOU-D)", 24: "normal (TOU-B)",
	25: "normal (TOU-P)", 26: "normal (generator)", 27: "waiting to charge", 28: "normal (SS)",
}

var solaxCharge = []string{"discharging", "charging", "stopped"}

func (s *solax) Poll(i *model.Inverter) error {
	r, err := s.in(0x0000, 0x28)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a] }
	sv := func(a int) float64 { return float64(s16(v(a))) }
	nb := *i
	nb.GridVoltageV = model.F(round(float64(v(0x0000))/10, 1))
	nb.GridCurrentA = model.F(round(sv(0x0001)/10, 1))
	nb.GridPowerW = model.F(sv(0x0002))
	nb.OutputPowerW = nb.GridPowerW
	nb.GridFrequencyHz = model.F(round(float64(v(0x0007))/100, 2))
	nb.PV = []model.PVInput{
		{VoltageV: round(float64(v(0x0003))/10, 1), CurrentA: round(float64(v(0x0005))/10, 1), PowerW: float64(v(0x000A))},
		{VoltageV: round(float64(v(0x0004))/10, 1), CurrentA: round(float64(v(0x0006))/10, 1), PowerW: float64(v(0x000B))},
	}
	code := int(v(0x0009))
	nb.StateCode = model.I(code)
	if n, ok := solaxRunMode[code]; ok {
		nb.State = n
	} else {
		nb.State = fmt.Sprintf("run mode %d", code)
	}
	nb.BatteryVoltageV = model.F(round(sv(0x0014)/10, 1))
	nb.BatteryCurrentA = model.F(round(sv(0x0015)/10, 1))
	nb.BatteryPowerW = model.F(sv(0x0016)) // replaced by voltage x current in Finish
	nb.BatteryTempC = model.F(sv(0x0018))
	nb.ChargeState = ""
	if c := int(v(0x0019)); c < len(solaxCharge) {
		nb.ChargeState = solaxCharge[c]
	}
	nb.StatusFlags = nil
	if v(0x001A) == 1 {
		nb.StatusFlags = append(nb.StatusFlags, "off grid")
	}
	if v(0x0017) == 0 {
		nb.StatusFlags = append(nb.StatusFlags, "BMS disconnected")
	}
	nb.BatterySOCPct = model.F(float64(v(0x001C)))
	nb.BMSChargeLimitA = model.F(round(float64(v(0x0024))/10, 1))
	nb.BMSDischargeLimitA = model.F(round(float64(v(0x0025))/10, 1))

	nb.Today, nb.Totals = cloneEnergy(i.Today), cloneEnergy(i.Totals)
	if !s.skipStatus {
		if x, err := s.in(0x0040, 0x15); err == nil {
			s.status(x, &nb)
		} else if rejected(err) {
			s.skipStatus = true
		}
	}
	if !s.skipHistory {
		if x, err := s.in(0x0088, 0x14); err == nil {
			s.history(x, &nb)
		} else if rejected(err) {
			s.skipHistory = true
		}
	}
	if !s.skipCells {
		if x, err := s.in(0x00BA, 6); err == nil {
			setTemp(&nb, "battery highest", round(float64(s16(x[0]))/10, 1), true)
			setTemp(&nb, "battery lowest", round(float64(s16(x[1]))/10, 1), true)
			nb.BatterySOHPct = model.F(float64(x[5]))
		} else if rejected(err) {
			s.skipCells = true
		}
	}
	if !s.serialDone {
		if sn, err := s.c.ReadHolding(s.slave, 0x0000, 7); err == nil {
			s.serial, s.serialDone = asciiRegs(sn), true
		} else if rejected(err) {
			s.serialDone = true
		}
	}
	nb.SerialNo = s.serial
	*i = nb
	return nil
}

// status applies 0x0040..0x0054: fault words, EPS output, energy to the grid.
func (s *solax) status(x []uint16, i *model.Inverter) {
	v := func(a int) uint16 { return x[a-0x0040] }
	inv := uint32(v(0x0041))<<16 | uint32(v(0x0040))
	bms := uint32(v(0x0045))<<16 | uint32(v(0x0044))
	i.FaultBitsRaw = fmt.Sprintf("%08x%04x%08x", inv, v(0x0043), bms)
	i.Faults = nil
	if inv != 0 {
		i.Faults = append(i.Faults, fmt.Sprintf("inverter fault 0x%08X", inv))
	}
	if m := v(0x0043); m != 0 {
		i.Faults = append(i.Faults, fmt.Sprintf("manager fault 0x%04X", m))
	}
	if bms != 0 {
		i.Faults = append(i.Faults, fmt.Sprintf("BMS fault 0x%08X", bms))
	}
	i.BackupPhases = []model.ACPhase{{VoltageV: round(float64(v(0x004C))/10, 1), CurrentA: round(float64(v(0x004D))/10, 1)}}
	i.BackupLoadPowerW = model.F(float64(v(0x004E)))
	i.OutputFreqHz = model.F(round(float64(v(0x004F))/100, 2))
	i.Today.GridExportKWh = model.F(round(float64(v(0x0050))/10, 1))
	i.Totals.GridExportKWh = model.F(round(u32(v(0x0052), v(0x0053))/10, 1))
	// The meter's counters (0.01 kWh) are more complete than the inverter's
	// own when a meter is fitted: they also count import.
	if exp, imp := u32(v(0x0048), v(0x0049)), u32(v(0x004A), v(0x004B)); exp != 0 || imp != 0 {
		i.Totals.GridExportKWh = model.F(round(exp/100, 2))
		i.Totals.GridImportKWh = model.F(round(imp/100, 2))
	}
}

// history applies 0x0088..0x009B: run times, EPS yield, battery charge energy,
// meter energy today.
func (s *solax) history(x []uint16, i *model.Inverter) {
	v := func(a int) uint16 { return x[a-0x0088] }
	i.Totals.InverterHours = model.F(round(u32(v(0x0088), v(0x0089))/10, 1))
	i.Today.BatteryChargeKWh = model.F(round(float64(v(0x0091))/10, 1))
	i.Totals.BatteryChargeKWh = model.F(round(u32(v(0x0092), v(0x0093))/10, 1))
	if exp, imp := u32(v(0x0098), v(0x0099)), float64(v(0x009A)); exp != 0 || imp != 0 {
		i.Today.GridExportKWh = model.F(round(exp/100, 2))
		i.Today.GridImportKWh = model.F(round(imp/100, 2))
	}
}
