package rs485

import (
	"fmt"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// GoodWe grid-tie inverters RS485 Modbus RTU, read side only.
//
// Source: "Register Map for GoodWe ModBus Protocol" V1.5 (2020-05-26).
// Function 3; 32-bit values take two registers, HIGH word first. 9600 8N1;
// the factory address is 247. Grid-tie only: no battery.
//
// goodwe (DT / SDT and other models with the 0x0200 map), one read per cycle:
//
//	0x0220..0x0236  error code, total energy and hours, PV1 / PV2, grid phases
//	                and frequencies, feed-in power, state, heatsink temperature,
//	                energy today
//
// Once: 0x0200..0x0207 serial number, 0x0210..0x0214 model name.
//
// goodwe_mt (MT series, 0x0300 map), per cycle:
//
//	0x0300..0x0320  PV1 / PV2, grid phases and frequencies, feed-in power (low
//	                word), work mode, temperature, error, total energy and
//	                hours, firmware, warning, bus voltage, energy today
//	0x0352..0x035A  feed-in power (both words), PV3 / PV4 (best effort)
//
// The document gives energy in "0.1KW"; it is read as 0.1 kWh. Not yet run
// on a real inverter.
type goodwe struct {
	c     *modbus.Client
	slave byte
	mt    bool

	infoDone         bool
	infoTries        int
	serial, model    string
	skipMTExtra      bool
	pv3Seen, pv4Seen bool
}

func newGoodwe(c *modbus.Client, slave byte, mt bool) *goodwe {
	return &goodwe{c: c, slave: slave, mt: mt}
}

func (g *goodwe) read(start, n uint16) ([]uint16, error) { return g.c.ReadHolding(g.slave, start, n) }

var goodweState = []string{"waiting", "normal", "fault", "permanent fault"}

func goodweStateName(code int) string {
	if code < len(goodweState) {
		return goodweState[code]
	}
	return fmt.Sprintf("state %d", code)
}

func (g *goodwe) Poll(i *model.Inverter) error {
	if g.mt {
		return g.pollMT(i)
	}
	r, err := g.read(0x0220, 0x17)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a-0x0220] }
	nb := *i
	nb.PV = []model.PVInput{goodwePV(v(0x0226), v(0x0228)), goodwePV(v(0x0227), v(0x0229))}
	goodweGrid(&nb, [3]uint16{v(0x022A), v(0x022B), v(0x022C)}, [3]uint16{v(0x022D), v(0x022E), v(0x022F)}, v(0x0230))
	nb.OutputPowerW = model.F(float64(v(0x0233)))
	nb.GridPowerW = nb.OutputPowerW // a grid-tie inverter feeds everything to the grid
	code := int(v(0x0234))
	nb.StateCode, nb.State = model.I(code), goodweStateName(code)
	setTemp(&nb, "heatsink", round(float64(s16(v(0x0235)))/10, 1), true)
	goodweErr(&nb, u32be(v(0x0220), v(0x0221)))
	nb.Totals = &model.InverterEnergy{PVEnergyKWh: model.F(round(u32be(v(0x0222), v(0x0223))/10, 1)),
		InverterHours: model.F(u32be(v(0x0224), v(0x0225)))}
	nb.Today = &model.InverterEnergy{PVEnergyKWh: model.F(round(float64(v(0x0236))/10, 1))}

	if !g.infoDone && g.infoTries < 3 {
		g.infoTries++
		if sn, err := g.read(0x0200, 8); err == nil {
			g.serial, g.infoDone = asciiRegs(sn), true
			if m, err := g.read(0x0210, 5); err == nil {
				g.model = asciiRegs(m)
			}
		}
	}
	nb.SerialNo, nb.Version = g.serial, g.model
	*i = nb
	return nil
}

func (g *goodwe) pollMT(i *model.Inverter) error {
	r, err := g.read(0x0300, 0x21)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a-0x0300] }
	nb := *i
	nb.PV = []model.PVInput{goodwePV(v(0x0300), v(0x0302)), goodwePV(v(0x0301), v(0x0303))}
	goodweGrid(&nb, [3]uint16{v(0x0304), v(0x0305), v(0x0306)}, [3]uint16{v(0x0307), v(0x0308), v(0x0309)}, v(0x030A))
	power := float64(v(0x030D)) // low word only; replaced below when 0x0352 can be read
	code := int(v(0x030E))
	nb.StateCode, nb.State = model.I(code), goodweStateName(code)
	setTemp(&nb, "internal", round(float64(s16(v(0x030F)))/10, 1), true)
	goodweErr(&nb, u32be(v(0x0310), v(0x0311)))
	nb.Totals = &model.InverterEnergy{PVEnergyKWh: model.F(round(u32be(v(0x0312), v(0x0313))/10, 1)),
		InverterHours: model.F(u32be(v(0x0314), v(0x0315)))}
	nb.Version = fmt.Sprintf("firmware %d", v(0x0316))
	if w := v(0x0317); w != 0 {
		nb.Faults = append(nb.Faults, fmt.Sprintf("warning code %d", w))
	}
	nb.BusVoltageV = model.F(round(float64(v(0x031C))/10, 1))
	nb.Today = &model.InverterEnergy{PVEnergyKWh: model.F(round(float64(v(0x0320))/10, 1))}

	if !g.skipMTExtra {
		if x, err := g.read(0x0352, 9); err == nil {
			power = u32be(x[0], x[1])
			// PV3 / PV4 are listed only once they have reported something.
			if x[5] != 0 || x[7] != 0 {
				g.pv3Seen = true
			}
			if x[6] != 0 || x[8] != 0 {
				g.pv4Seen = true
			}
			if g.pv3Seen {
				nb.PV = append(nb.PV, goodwePV(x[5], x[7]))
			}
			if g.pv4Seen {
				nb.PV = append(nb.PV, goodwePV(x[6], x[8]))
			}
		} else if rejected(err) {
			g.skipMTExtra = true
		}
	}
	nb.OutputPowerW = model.F(power)
	nb.GridPowerW = nb.OutputPowerW
	*i = nb
	return nil
}

func goodwePV(volts, amps uint16) model.PVInput {
	v, a := round(float64(volts)/10, 1), round(float64(amps)/10, 1)
	return model.PVInput{VoltageV: v, CurrentA: a, PowerW: round(v*a, 0)}
}

// goodweGrid sets the grid phases; phases 2 and 3 only when they carry a voltage.
func goodweGrid(i *model.Inverter, volts, amps [3]uint16, freq uint16) {
	i.GridPhases = nil
	for n := 0; n < 3; n++ {
		v := round(float64(volts[n])/10, 1)
		if n > 0 && v < 50 {
			continue
		}
		i.GridPhases = append(i.GridPhases, model.ACPhase{VoltageV: v, CurrentA: round(float64(amps[n])/10, 1)})
	}
	i.GridVoltageV, i.GridCurrentA = model.F(i.GridPhases[0].VoltageV), model.F(i.GridPhases[0].CurrentA)
	i.GridFrequencyHz = model.F(round(float64(freq)/100, 2))
}

func goodweErr(i *model.Inverter, code float64) {
	i.FaultCodes, i.Faults = nil, nil
	if code != 0 {
		i.FaultBitsRaw = fmt.Sprintf("%08x", uint32(code))
		i.Faults = append(i.Faults, fmt.Sprintf("error code 0x%08X", uint32(code)))
	} else {
		i.FaultBitsRaw = ""
	}
}
