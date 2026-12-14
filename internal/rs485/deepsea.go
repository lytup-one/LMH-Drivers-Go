package rs485

import (
	"fmt"
	"strings"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// DeepSea (DSE) generator controllers RS485 Modbus RTU, read side only.
//
// Source: "Modbus register DeepSea 86xx" (GenComm page 4, basic
// instrumentation, registers 1024..1103, and page 8, alarms, from 2048).
// Function 3. The document does not give the word order of the 32-bit values;
// it is learnt from the first voltage read (see wordOrder). Values outside the
// documented minimum / maximum are treated as not reported (the controller
// uses out-of-range codes for a missing or failed sensor). The document gives
// no line settings or address: 9600 8N1, slave 1 by default here; set what
// the controller shows.
//
// Per cycle: 1024..1103 engine (oil pressure kPa, coolant / oil temperature,
// fuel level, charge alternator and battery voltage, speed), generator
// (frequency, L-N and L-L voltages, currents, power per phase), mains
// (frequency, voltages, currents, power).
//
// Best effort: 2048.. alarm words (one 4-bit code per alarm), reported raw.
// The document has no running state or run-hours registers. Not yet run on a
// real controller.
type deepsea struct {
	c     *modbus.Client
	slave byte
	order wordOrder

	skipAlarms bool
}

func newDeepsea(c *modbus.Client, slave byte) *deepsea { return &deepsea{c: c, slave: slave} }

func (d *deepsea) Poll(g *model.Generator) error {
	r, err := d.c.ReadHolding(d.slave, 1024, 80)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a-1024] }
	// in returns x when it is inside the documented range, else nil.
	in := func(x, lo, hi float64) *float64 {
		if x < lo || x > hi {
			return nil
		}
		return model.F(x)
	}
	d.order.learn(v(1032), v(1033))
	d.order.learn(v(1060), v(1061))
	u := func(a int) float64 { return float64(d.order.u32(v(a), v(a+1))) }
	s := func(a int) float64 { return d.order.s32(v(a), v(a+1)) }

	ng := *g
	ng.OilPressureKPa = in(float64(v(1024)), 0, 10000)
	ng.CoolantTempC = in(float64(s16(v(1025))), -50, 200)
	ng.OilTempC = in(float64(s16(v(1026))), -50, 200)
	ng.FuelLevelPct = in(float64(v(1027)), 0, 130)
	ng.ChargeAltVoltageV = in(round(float64(v(1028))/10, 1), 0, 40)
	ng.BatteryVoltageV = in(round(float64(v(1029))/10, 1), 0, 40)
	ng.EngineRPM = in(float64(v(1030)), 0, 6000)
	ng.FrequencyHz = model.F(round(float64(v(1031))/10, 1))
	if *ng.FrequencyHz > 70 {
		ng.FrequencyHz = model.F(0) // out of range: no output
	}

	ng.Phases, ng.PhasePowerW, ng.LineVoltagesV = nil, nil, nil
	var total float64
	for n := 0; n < 3; n++ {
		volts := round(u(1032+2*n)/10, 1)
		if n > 0 && volts < 50 && u(1044+2*n) == 0 {
			continue // phase not in use (single-phase set)
		}
		ng.Phases = append(ng.Phases, model.ACPhase{VoltageV: volts, CurrentA: round(u(1044+2*n)/10, 1)})
		w := s(1052 + 2*n)
		ng.PhasePowerW = append(ng.PhasePowerW, w)
		total += w
	}
	for n := 0; n < 3; n++ {
		ng.LineVoltagesV = append(ng.LineVoltagesV, round(u(1038+2*n)/10, 1))
	}
	ng.VoltageV, ng.CurrentA = model.F(ng.Phases[0].VoltageV), model.F(ng.Phases[0].CurrentA)
	ng.PowerW = model.F(total)

	ng.MainsFrequencyHz = model.F(round(float64(v(1059))/10, 1))
	ng.MainsPhases = nil
	var mains float64
	for n := 0; n < 3; n++ {
		volts := round(u(1060+2*n)/10, 1)
		if n > 0 && volts < 50 && u(1076+2*n) == 0 {
			continue
		}
		ng.MainsPhases = append(ng.MainsPhases, model.ACPhase{VoltageV: volts, CurrentA: round(u(1076+2*n)/10, 1)})
		mains += s(1084 + 2*n)
	}
	ng.MainsVoltageV = model.F(ng.MainsPhases[0].VoltageV)
	ng.MainsPowerW = model.F(mains)

	if !d.skipAlarms {
		if a, err := d.c.ReadHolding(d.slave, 2048, 1); err == nil {
			words := (int(a[0]) + 3) / 4
			if words > 0 && words < 125 {
				if w, err := d.c.ReadHolding(d.slave, 2049, uint16(words)); err == nil {
					var sb strings.Builder
					for _, x := range w {
						fmt.Fprintf(&sb, "%04x", x)
					}
					ng.AlarmsRaw = sb.String()
				}
			}
		} else if rejected(err) {
			d.skipAlarms = true
		}
	}
	*g = ng
	return nil
}
