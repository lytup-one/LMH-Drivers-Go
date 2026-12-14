package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Sofar storage inverter (ME3000SP type) RS485 Modbus RTU, read side only.
//
// Source: "SOFARSOLAR ModBus-RTU Communication Protocol" (2017-11-27), the
// storage inverter address list 0x0200..0x0245, read with function 3. 32-bit
// counters take two registers, HIGH word first. 9600 8N1, slave 1.
//
// One read per cycle: 0x0200..0x0245 (state, fault words, grid phases,
// battery, feed-in, load, PV generation, EPS output, energy counters,
// temperatures, battery fault words).
//
// Not stated in the document, taken from the register names: battery current
// and power are positive while charging ("Charge/Discharge"), feed-in power is
// positive while exporting ("Feed in/out"), and the battery temperature is in
// whole degC (no unit given; the inverter temperatures next to it are 1 degC).
// The inverter has no PV inputs of its own: "power of generation" (0x0215) is
// reported as the PV total. Not yet run on a real inverter.
type sofar struct {
	c     *modbus.Client
	slave byte
}

func newSofar(c *modbus.Client, slave byte) *sofar { return &sofar{c: c, slave: slave} }

var sofarState = []string{"waiting", "charging check", "charging", "discharging check", "discharging", "EPS", "fault", "permanent fault"}

// Fault message bytes 0..9 (ID01..ID80); register 0x0201 holds byte 1 in its
// high byte and byte 0 in its low byte, and so on. "" = reserved.
var sofarFaultBits = [10][8]string{
	{"grid over-voltage", "grid under-voltage", "grid over-frequency", "grid under-frequency", "battery over-voltage"},
	{"LLC bus over-voltage (hardware)", "bus over-voltage (hardware)", "buck-boost over-current (hardware)", "battery over-current (hardware)", "", "", "output over-current (hardware)"},
	{"grid current sampling error", "DCI sampling error", "grid voltage sampling error", "", "main chip fault", "auxiliary power fault"},
	{"LLC bus over-current", "bus over-voltage (software)", "battery over-current", "DCI over-current", "output over-current (software)", "buck over-current", "output over-current"},
	{},
	{},
	{"grid voltage differs between DSPs", "grid frequency differs between DSPs", "DCI differs between DSPs", "battery communication fault", "SPI communication fault", "SCI communication fault", "relay fault"},
	{"inverter over-temperature", "boost over-temperature", "environment over-temperature"},
	{"grid over-current (unrecoverable)", "bus over-voltage (unrecoverable)", "EPS battery over-current (unrecoverable)", "", "", "output over-current (unrecoverable)"},
	{"", "", "EEPROM write fault (unrecoverable)", "EEPROM read fault (unrecoverable)", "relay fault (unrecoverable)"},
}

// sofarFaults names the set bits of the five fault registers.
func sofarFaults(words []uint16) []string {
	var out []string
	for w, word := range words {
		for half := 0; half < 2; half++ { // low byte = even byte number
			b := byte(word >> (8 * half))
			for bit := 0; bit < 8; bit++ {
				if b&(1<<bit) == 0 {
					continue
				}
				byteNo := 2*w + half
				if name := sofarFaultBits[byteNo][bit]; name != "" {
					out = append(out, name)
				} else {
					out = append(out, fmt.Sprintf("fault ID%02d", 8*byteNo+bit+1))
				}
			}
		}
	}
	return out
}

func (s *sofar) Poll(i *model.Inverter) error {
	r, err := s.c.ReadHolding(s.slave, 0x0200, 0x46)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a-0x0200] }
	sv := func(a int) float64 { return float64(s16(v(a))) }
	nb := *i
	code := int(v(0x0200))
	nb.StateCode = model.I(code)
	if code < len(sofarState) {
		nb.State = sofarState[code]
	} else {
		nb.State = fmt.Sprintf("state %d", code)
	}
	nb.FaultBitsRaw = fmt.Sprintf("%04x%04x%04x%04x%04x", v(0x0201), v(0x0202), v(0x0203), v(0x0204), v(0x0205))

	// Phases B and C read zero on single-phase models.
	nb.GridPhases = nil
	for n := 0; n < 3; n++ {
		volts := round(float64(v(0x0206+2*n))/10, 1)
		if n > 0 && volts < 50 {
			continue
		}
		nb.GridPhases = append(nb.GridPhases, model.ACPhase{VoltageV: volts, CurrentA: round(sv(0x0207+2*n)/100, 2)})
	}
	nb.GridVoltageV, nb.GridCurrentA = model.F(nb.GridPhases[0].VoltageV), model.F(nb.GridPhases[0].CurrentA)
	nb.GridFrequencyHz = model.F(round(float64(v(0x020C))/100, 2))

	nb.BatteryVoltageV = model.F(round(float64(v(0x020E))/10, 1))
	nb.BatteryCurrentA = model.F(round(sv(0x020F)/100, 2))
	nb.BatterySOCPct = model.F(float64(v(0x0210)))
	nb.BatteryTempC = model.F(sv(0x0211))
	nb.GridPowerW = model.F(sv(0x0212) * 10)
	nb.LoadPowerW = model.F(float64(v(0x0213)) * 10)
	nb.OutputPowerW = model.F(sv(0x0214) * 10)
	nb.PV = nil
	nb.PVTotalOnly = true
	nb.PVPowerW = model.F(float64(v(0x0215)) * 10)
	nb.BackupPhases = []model.ACPhase{{VoltageV: round(float64(v(0x0216))/10, 1)}}
	nb.BackupLoadPowerW = model.F(float64(v(0x0217)) * 10)

	hundredth := func(x uint16) *float64 { return model.F(round(float64(x)/100, 2)) }
	total := func(a int) *float64 { return model.F(u32be(v(a), v(a+1))) }
	nb.Today = &model.InverterEnergy{PVEnergyKWh: hundredth(v(0x0218)), GridExportKWh: hundredth(v(0x0219)),
		GridImportKWh: hundredth(v(0x021A)), LoadEnergyKWh: hundredth(v(0x021B))}
	nb.Totals = &model.InverterEnergy{PVEnergyKWh: total(0x021C), GridExportKWh: total(0x021E),
		GridImportKWh: total(0x0220), LoadEnergyKWh: total(0x0222), InverterHours: total(0x0244)}

	setTemp(&nb, "inner", sv(0x0238), true)
	setTemp(&nb, "heatsink", sv(0x0239), true)
	nb.Faults = sofarFaults(r[1:6])
	if w := v(0x022B); w != 0 {
		nb.Faults = append(nb.Faults, fmt.Sprintf("inverter alert word 0x%04X", w))
	}
	for n := 0; n < 5; n++ {
		if w := v(0x023D + n); w != 0 {
			nb.Faults = append(nb.Faults, fmt.Sprintf("battery fault word %d = 0x%04X", n+1, w))
		}
	}
	*i = nb
	return nil
}
