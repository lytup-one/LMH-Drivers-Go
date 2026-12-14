package rs485

import (
	"fmt"
	"strings"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
)

// Datakom D-500 / D-700 generator controllers RS485 Modbus RTU, read side only.
//
// Source: the Modbus register shortlist of the D-500 User Manual Rev_06
// (firmware V-5.8). Function 3 (the shortlist does not name it); "COEFF. x10"
// means the register holds the value times 10. The word order of the 32-bit
// values is not given; it is learnt from the first voltage read (see
// wordOrder). The power registers have no unit in the shortlist: they are read
// as kW x 10. The power factor is listed as x 10; a value outside -1..1 after
// that scaling is not reported. 9600 8N1, slave 1 by default here.
//
// Per cycle: 10240..10341 mains and generator voltages (L-N, L-L), currents,
// active / reactive / apparent power, power factor, frequencies, battery
// voltage.
//
// Best effort:
//
//	10361..10376  oil pressure (bar), engine / oil temperature, fuel level, rpm
//	10504..10551  shutdown, load-dump and warning alarm bits (raw: the bit
//	              definitions are not in the shortlist)
//	10604..10611  operation status, mode, hardware / software version
//	10616..10645  counters: runs, engine hours, active energy
type datakom struct {
	c     *modbus.Client
	slave byte
	order wordOrder

	skipEngine, skipAlarms, skipStatus, skipCounters bool
}

func newDatakom(c *modbus.Client, slave byte) *datakom { return &datakom{c: c, slave: slave} }

func (d *datakom) read(start, n uint16) ([]uint16, error) { return d.c.ReadHolding(d.slave, start, n) }

var datakomStatus = []string{"at rest", "wait before fuel", "engine preheat", "wait oil flash off", "crank rest", "cranking",
	"running at idle speed", "engine heating", "running off load", "synchronizing to mains", "load transfer to genset",
	"genset breaker activation", "genset breaker timer", "master genset on load", "peak lopping", "power exporting",
	"slave genset on load", "synchronizing back to mains", "load transfer to mains", "mains breaker activation",
	"mains breaker timer", "stop with cooldown", "cooling down", "stop at idle speed", "immediate stop", "engine stopping"}

var datakomMode = []string{"stop", "auto", "manual", "test"}

func (d *datakom) Poll(g *model.Generator) error {
	r, err := d.read(10240, 102)
	if err != nil {
		return err
	}
	v := func(a int) uint16 { return r[a-10240] }
	d.order.learn(v(10246), v(10247))
	d.order.learn(v(10240), v(10241))
	u := func(a int) float64 { return float64(d.order.u32(v(a), v(a+1))) / 10 }
	s := func(a int) float64 { return d.order.s32(v(a), v(a+1)) / 10 }

	ng := *g
	phases := func(volt, amp int) []model.ACPhase {
		var out []model.ACPhase
		for n := 0; n < 3; n++ {
			pv, pa := round(u(volt+2*n), 1), round(u(amp+2*n), 1)
			if n > 0 && pv < 50 && pa == 0 {
				continue
			}
			out = append(out, model.ACPhase{VoltageV: pv, CurrentA: pa})
		}
		return out
	}
	ng.Phases = phases(10246, 10270)
	ng.VoltageV, ng.CurrentA = model.F(ng.Phases[0].VoltageV), model.F(ng.Phases[0].CurrentA)
	ng.LineVoltagesV = []float64{round(u(10258), 1), round(u(10260), 1), round(u(10262), 1)}
	ng.PowerW = model.F(round(s(10294)*1000, 0))
	ng.ReactiveVAr = model.F(round(s(10310)*1000, 0))
	ng.ApparentVA = model.F(round(u(10326)*1000, 0))
	ng.PowerFactor = pf10(v(10335))
	ng.FrequencyHz = model.F(round(float64(v(10339))/100, 2))
	ng.BatteryVoltageV = model.F(round(float64(v(10341))/100, 2))

	ng.MainsPhases = phases(10240, 10264)
	ng.MainsVoltageV = model.F(ng.MainsPhases[0].VoltageV)
	ng.MainsPowerW = model.F(round(s(10292)*1000, 0))
	ng.MainsFrequencyHz = model.F(round(float64(v(10338))/100, 2))

	if !d.skipEngine {
		if e, err := d.read(10361, 16); err == nil {
			t := func(n int) float64 { return round(float64(s16(e[n]))/10, 1) }
			ng.OilPressureKPa = model.F(round(float64(e[0])*10, 0)) // bar x 10 -> kPa
			ng.CoolantTempC = model.F(t(1))
			ng.FuelLevelPct = model.F(round(float64(e[2])/10, 1))
			ng.OilTempC = model.F(t(3))
			ng.EngineRPM = model.F(float64(e[15]))
		} else if rejected(err) {
			d.skipEngine = true
		}
	}
	if !d.skipAlarms {
		if a, err := d.read(10504, 48); err == nil {
			var sb strings.Builder
			nonzero := false
			for _, x := range a {
				fmt.Fprintf(&sb, "%04x", x)
				nonzero = nonzero || x != 0
			}
			ng.AlarmsRaw = ""
			if nonzero {
				ng.AlarmsRaw = sb.String() // shutdown (16 words), load dump (16), warning (16)
			}
		} else if rejected(err) {
			d.skipAlarms = true
		}
	}
	if !d.skipStatus {
		if st, err := d.read(10604, 8); err == nil {
			code := int(st[0])
			ng.StateCode = model.I(code)
			if code < len(datakomStatus) {
				ng.State = datakomStatus[code]
			} else {
				ng.State = fmt.Sprintf("status %d", code)
			}
			if m := int(st[1]); m < len(datakomMode) {
				ng.Mode = datakomMode[m]
			}
			ng.Version = fmt.Sprintf("hw %d, sw %d", st[6], st[7])
		} else if rejected(err) {
			d.skipStatus = true
		}
	}
	if !d.skipCounters {
		if c, err := d.read(10616, 30); err == nil {
			cu := func(a int) float64 { return float64(d.order.u32(c[a-10616], c[a-10615])) }
			ng.Totals = &model.GeneratorTotals{
				Starts:    model.F(cu(10616)),
				RunHours:  model.F(round(cu(10622)/100, 2)),
				EnergyKWh: model.F(round(cu(10628)/10, 1)),
			}
		} else if rejected(err) {
			d.skipCounters = true
		}
	}
	*g = ng
	return nil
}

// pf10 is a power factor stored x 10, or nil when that gives a value outside -1..1.
func pf10(raw uint16) *float64 {
	pf := float64(s16(raw)) / 10
	if pf < -1 || pf > 1 {
		return nil
	}
	return model.F(round(pf, 2))
}
