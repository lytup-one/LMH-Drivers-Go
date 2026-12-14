package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Huawei SUN2000 inverter RS485 Modbus RTU, read side only.
//
// Source: "Huawei SUN2000 Modbus Register Map: TCP, SDongle & RS485"
// (ModbusManager guide, from Huawei's Modbus Interface Definitions). All reads
// are function 3; addresses are used as written. 32-bit values take two
// registers, HIGH word first; "gain" means divide. Only the blocks Huawei
// defines may be read: a request that runs into an undefined address is
// refused as a whole (exception 2). 9600 8N1, address 1 (settable).
//
// Polled every cycle:
//
//	32016..      PV string voltage (0.1 V) / current (0.01 A), as many strings
//	             as register 30071 says (2 until it has been read)
//	32064..32095 DC input power, phase voltages and currents, active and
//	             reactive power, power factor, frequency, temperature, state
//	32106..32117 total and daily energy yield
//
// Best effort (a block the inverter rejects is not asked again):
//
//	37100..37137 DTSU666-H power meter (grid side; > 0 = export)
//	37758..37787 LUNA2000 battery: SOC, state, charge / discharge power, energy
//
// Once: 30000 model name, 30015 serial, 30071 number of strings.
//
// The battery power register (37765) has no documented sign; it is taken as
// positive while charging, as Huawei documents for the per-unit register. No
// battery voltage or current is in the map, so the battery is reported by SOC
// and power only. Not yet run on a real inverter.
type huawei struct {
	c     *modbus.Client
	slave byte

	strings            int
	infoDone           bool
	infoTries          int
	model, serial      string
	skipMeter, skipBat bool
}

func newHuawei(c *modbus.Client, slave byte) *huawei { return &huawei{c: c, slave: slave, strings: 2} }

func (h *huawei) read(start, n uint16) ([]uint16, error) { return h.c.ReadHolding(h.slave, start, n) }

func huaweiState(code int) string {
	switch {
	case code <= 3:
		return "standby"
	case code == 0x0100:
		return "starting"
	case code == 0x0200:
		return "on-grid"
	case code == 0x0201:
		return "on-grid, power limited"
	case code == 0x0202:
		return "on-grid, self-derating"
	case code == 0x0203:
		return "off-grid running"
	case code == 0x0300:
		return "shutdown: fault"
	case code == 0x0301:
		return "shutdown: command"
	case code >= 0x0302 && code <= 0x0308:
		return "shutdown"
	case code >= 0x0401 && code <= 0x0405:
		return "grid scheduling"
	case code == 0x0600:
		return "inspecting"
	case code == 0x0700:
		return "AFCI self-check"
	case code == 0x0800:
		return "I-V scanning"
	case code == 0x0900:
		return "DC input detection"
	case code == 0xA000:
		return "standby: no irradiation"
	}
	return fmt.Sprintf("state 0x%04X", code)
}

func (h *huawei) Poll(i *model.Inverter) error {
	if !h.infoDone && h.infoTries < 3 {
		h.infoTries++
		h.readInfo()
	}
	pv, err := h.read(32016, uint16(2*h.strings))
	if err != nil {
		return err
	}
	ac, err := h.read(32064, 32)
	if err != nil {
		return err
	}
	en, err := h.read(32106, 12)
	if err != nil {
		return err
	}
	nb := *i
	nb.PV = nil
	for n := 0; n < h.strings; n++ {
		v, a := round(float64(s16(pv[2*n]))/10, 1), round(float64(s16(pv[2*n+1]))/100, 2)
		nb.PV = append(nb.PV, model.PVInput{VoltageV: v, CurrentA: a, PowerW: round(v*a, 0)})
	}
	a := func(addr int) uint16 { return ac[addr-32064] }
	s32 := func(addr int) float64 { return s32be(a(addr), a(addr+1)) }
	nb.PVTotalOnly = true
	nb.PVPowerW = model.F(s32(32064)) // kW / 1000 = W

	// Phases B and C are not valid on single-phase models: they are kept only
	// when they hold a mains-like voltage.
	nb.GridPhases = nil
	for n := 0; n < 3; n++ {
		volts := round(float64(a(32069+n))/10, 1)
		if n > 0 && (volts < 50 || volts > 500) {
			continue
		}
		nb.GridPhases = append(nb.GridPhases, model.ACPhase{VoltageV: volts, CurrentA: round(s32(32072+2*n)/1000, 2)})
	}
	nb.GridVoltageV, nb.GridCurrentA = model.F(nb.GridPhases[0].VoltageV), model.F(nb.GridPhases[0].CurrentA)
	nb.OutputPowerW = model.F(s32(32080))
	nb.LoadPF = model.F(round(float64(s16(a(32084)))/1000, 3))
	nb.GridFrequencyHz = model.F(round(float64(a(32085))/100, 2))
	setTemp(&nb, "internal", round(float64(s16(a(32087)))/10, 1), true)
	code := int(a(32089))
	nb.StateCode = model.I(code)
	nb.State = huaweiState(code)
	nb.FaultCodes = nil
	if f := int(a(32090)); f != 0 {
		nb.FaultCodes = []int{f}
	}

	nb.Today, nb.Totals = cloneEnergy(i.Today), cloneEnergy(i.Totals)
	nb.Totals.PVEnergyKWh = model.F(round(u32be(en[0], en[1])/100, 2))
	nb.Today.PVEnergyKWh = model.F(round(u32be(en[8], en[9])/100, 2))

	if !h.skipMeter {
		if r, err := h.read(37100, 38); err == nil {
			h.meter(r, &nb)
		} else if rejected(err) {
			h.skipMeter = true
		}
	}
	if !h.skipBat {
		if r, err := h.read(37758, 30); err == nil {
			h.battery(r, &nb)
		} else if rejected(err) {
			h.skipBat = true
		}
	}
	nb.SerialNo, nb.Version = h.serial, h.model
	*i = nb
	return nil
}

func (h *huawei) readInfo() {
	if r, err := h.read(30000, 15); err == nil {
		h.model = asciiRegs(r)
	} else if !rejected(err) {
		return
	}
	if r, err := h.read(30015, 10); err == nil {
		h.serial = asciiRegs(r)
	}
	if r, err := h.read(30071, 1); err == nil && r[0] >= 1 && r[0] <= 24 {
		h.strings = int(r[0])
	}
	h.infoDone = true
}

// meter applies 37100..37137 when the meter reports itself online.
func (h *huawei) meter(r []uint16, i *model.Inverter) {
	m := func(addr int) uint16 { return r[addr-37100] }
	s32 := func(addr int) float64 { return s32be(m(addr), m(addr+1)) }
	if m(37100) != 1 {
		return
	}
	i.GridPowerW = model.F(s32(37113))
	i.Totals.GridExportKWh = model.F(round(s32(37119)/100, 2))
	i.Totals.GridImportKWh = model.F(round(s32(37121)/100, 2))
}

// battery applies 37758..37787. A battery that is offline (state 0) or has
// no rated capacity is not reported.
func (h *huawei) battery(r []uint16, i *model.Inverter) {
	b := func(addr int) uint16 { return r[addr-37758] }
	i.BatterySOCPct, i.BatteryPowerW = nil, nil // set again below while a battery reports
	if b(37762) == 0 || u32be(b(37758), b(37759)) == 0 {
		return
	}
	i.BatterySOCPct = model.F(round(float64(b(37760))/10, 1))
	i.BatteryPowerW = model.F(s32be(b(37765), b(37766)))
	i.Totals.BatteryChargeKWh = model.F(round(u32be(b(37780), b(37781))/100, 2))
	i.Totals.BatteryDischargeKWh = model.F(round(u32be(b(37782), b(37783))/100, 2))
	i.Today.BatteryChargeKWh = model.F(round(u32be(b(37784), b(37785))/100, 2))
	i.Today.BatteryDischargeKWh = model.F(round(u32be(b(37786), b(37787))/100, 2))
}
