package rs485

import (
	"strings"
	"testing"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
	"lmhcan/internal/serialport"
)

// fakeSlave answers reads with function fn from regs (missing = 0), at slave
// 1. Another function gets "illegal function"; a request that starts in
// reject gets "illegal data address".
func fakeSlave(fn byte, regs map[uint16]uint16, reject map[uint16]bool) *serialport.Fake {
	return &serialport.Fake{Respond: func(req []byte) []byte {
		f, slave, start, count, ok := modbus.ParseRequestFn(req)
		if !ok || slave != 1 {
			return nil
		}
		if f != fn {
			return modbus.BuildExceptionFn(f, slave, 1)
		}
		if reject[start] {
			return modbus.BuildExceptionFn(f, slave, 2)
		}
		out := make([]uint16, count)
		for i := range out {
			out[i] = regs[start+uint16(i)]
		}
		return modbus.BuildReplyFn(f, slave, out)
	}}
}

// fakeTwo answers function 3 from h and function 4 from in.
func fakeTwo(h, in map[uint16]uint16) *serialport.Fake {
	return &serialport.Fake{Respond: func(req []byte) []byte {
		f, slave, start, count, ok := modbus.ParseRequestFn(req)
		if !ok || slave != 1 {
			return nil
		}
		m := h
		if f == 4 {
			m = in
		}
		out := make([]uint16, count)
		for i := range out {
			out[i] = m[start+uint16(i)]
		}
		return modbus.BuildReplyFn(f, slave, out)
	}}
}

func neg16(v int) uint16 { return uint16(int16(v)) }

func ascii(m map[uint16]uint16, start uint16, s string) {
	for i := 0; i < len(s); i += 2 {
		hi, lo := s[i], byte(0)
		if i+1 < len(s) {
			lo = s[i+1]
		}
		m[start+uint16(i/2)] = uint16(hi)<<8 | uint16(lo)
	}
}

func pollInv(t *testing.T, p InverterPoller) model.Inverter {
	t.Helper()
	var inv model.Inverter
	if err := p.Poll(&inv); err != nil {
		t.Fatal(err)
	}
	if !inv.Ready() {
		t.Fatal("not ready after a good poll")
	}
	inv.Finish()
	return inv
}

func hasFault(i model.Inverter, s string) bool {
	for _, f := range i.Faults {
		if strings.Contains(f, s) {
			return true
		}
	}
	return false
}

func TestDeyePoll(t *testing.T) {
	m := map[uint16]uint16{
		0x01F4: 2,
		0x0204: 1234, 0x0205: 1, // 65536 + 1234 -> 6677.0 kWh
		0x0208: 55, 0x0209: 12, 0x020E: 87, 0x0211: 154,
		0x0216: 5000, 0x0217: 0,
		0x021C: 1450, 0x021D: 1385, // 45.0 / 38.5 degC
		0x024A: 1255, 0x024B: 5230, 0x024C: 76, 0x024E: neg16(-1500), 0x024F: neg16(-2875), // charging 28.75 A
		0x0256: 2301, 0x0271: 800, // buying 800 W
		0x0276: 520, 0x0279: 400, 0x027A: 410, 0x027B: 390,
		0x0284: 2299, 0x028D: 1500,
		0x02A0: 2100, 0x02A1: 1900, 0x02A4: 3500, 0x02A5: 60, 0x02A6: 3400, 0x02A7: 56,
		0x0229: 0x0001,
	}
	ascii(m, 0x0003, "2207123456")
	inv := pollInv(t, newDeye(&modbus.Client{P: fakeSlave(3, m, nil)}, 1))
	if inv.State != "normal" || inv.SerialNo != "2207123456" {
		t.Errorf("state %q serial %q", inv.State, inv.SerialNo)
	}
	near(t, "battery V", inv.BatteryVoltageV, 52.3)
	near(t, "battery A (charging +)", inv.BatteryCurrentA, 28.75)
	near(t, "battery temp", inv.BatteryTempC, 25.5)
	near(t, "SOC", inv.BatterySOCPct, 76)
	near(t, "grid power (buying -> negative)", inv.GridPowerW, -800)
	near(t, "output power", inv.OutputPowerW, 1200)
	near(t, "load", inv.LoadPowerW, 1500)
	near(t, "PV total", inv.PVPowerW, 4000)
	near(t, "battery charge total", inv.Totals.BatteryChargeKWh, 6677)
	near(t, "PV today", inv.Today.PVEnergyKWh, 15.4)
	near(t, "PV total energy", inv.Totals.PVEnergyKWh, 500)
	if inv.TempsC["dc"] != 45 || inv.TempsC["ac"] != 38.5 || inv.FaultBitsRaw != "000100000000000000000000" {
		t.Errorf("temps %v faults %q", inv.TempsC, inv.FaultBitsRaw)
	}
	if len(inv.GridPhases) != 0 {
		t.Error("grid phases without currents must not be invented")
	}
}

func TestHuaweiPoll(t *testing.T) {
	m := map[uint16]uint16{
		30071: 2,
		32016: 6000, 32017: 850, 32018: 5900, 32019: 800,
		32064: 0, 32065: 9800, // 9.8 kW DC
		32069: 2305, 32070: 0, 32071: 0, // single phase: B, C not valid
		32072: 0, 32073: 41000,
		32080: 0, 32081: 9500, 32084: 999, 32085: 5002, 32087: 412, 32089: 0x0200, 32090: 0,
		// 32106..32107 set below: 1234.56 kWh needs 32 bits
		32114: 0, 32115: 2540,
		37100: 1, 37113: 0xFFFF, 37114: neg16(-1200), 37119: 0, 37120: 5000, 37121: 0, 37122: 800,
		37758: 0, 37759: 10000, 37760: 655, 37762: 2, 37765: 0xFFFF, 37766: neg16(-2000),
	}
	ascii(m, 30000, "SUN2000-10KTL-M1")
	ascii(m, 30015, "HV2150012345")
	m[32107] = uint16(123456 & 0xFFFF)
	m[32106] = uint16(123456 >> 16)
	inv := pollInv(t, newHuawei(&modbus.Client{P: fakeSlave(3, m, nil)}, 1))
	if inv.State != "on-grid" || inv.Version != "SUN2000-10KTL-M1" || inv.SerialNo != "HV2150012345" {
		t.Errorf("state %q model %q serial %q", inv.State, inv.Version, inv.SerialNo)
	}
	if len(inv.PV) != 2 || inv.PV[0].VoltageV != 600 || inv.PV[0].CurrentA != 8.5 {
		t.Errorf("pv = %+v", inv.PV)
	}
	near(t, "PV total from the inverter", inv.PVPowerW, 9800)
	if len(inv.GridPhases) != 1 || inv.GridPhases[0].CurrentA != 41 {
		t.Errorf("single-phase grid = %+v", inv.GridPhases)
	}
	near(t, "active power", inv.OutputPowerW, 9500)
	near(t, "PF", inv.LoadPF, 0.999)
	near(t, "frequency", inv.GridFrequencyHz, 50.02)
	near(t, "yield total", inv.Totals.PVEnergyKWh, 1234.56)
	near(t, "yield today", inv.Today.PVEnergyKWh, 25.4)
	near(t, "meter (import -> negative)", inv.GridPowerW, -1200)
	near(t, "meter export", inv.Totals.GridExportKWh, 50)
	near(t, "battery SOC", inv.BatterySOCPct, 65.5)
	near(t, "battery power", inv.BatteryPowerW, -2000)
}

func TestHuaweiWithoutMeterOrBattery(t *testing.T) {
	m := map[uint16]uint16{32089: 0xA000}
	f := fakeSlave(3, m, map[uint16]bool{37100: true, 37758: true})
	h := newHuawei(&modbus.Client{P: f}, 1)
	inv := pollInv(t, h)
	if inv.State != "standby: no irradiation" || inv.BatterySOCPct != nil || inv.GridPowerW != nil {
		t.Errorf("inv = %+v", inv)
	}
	if !h.skipMeter || !h.skipBat {
		t.Error("rejected optional blocks must not be asked again")
	}
}

func TestSofarPoll(t *testing.T) {
	m := map[uint16]uint16{
		0x0200: 2, 0x0201: 1 | 1<<9, // grid OVP (byte 0 bit 0), bus OVP hardware (byte 1 bit 1)
		0x0206: 2302, 0x0207: neg16(-450),
		0x020C: 4998, 0x020D: 150, 0x020E: 512, 0x020F: 2930, 0x0210: 64, 0x0211: 27,
		0x0212: neg16(-120), 0x0213: 95, 0x0214: 140, 0x0215: 310, 0x0216: 2300, 0x0217: 20,
		0x0218: 1530, 0x021A: 270, 0x021C: 0, 0x021D: 4321, 0x0238: 41, 0x0239: 47,
		0x023D: 0x0004,
	}
	inv := pollInv(t, newSofar(&modbus.Client{P: fakeSlave(3, m, nil)}, 1))
	if inv.State != "charging" || len(inv.GridPhases) != 1 {
		t.Errorf("state %q phases %+v", inv.State, inv.GridPhases)
	}
	near(t, "grid current", inv.GridCurrentA, -4.5)
	near(t, "battery V", inv.BatteryVoltageV, 51.2)
	near(t, "battery A", inv.BatteryCurrentA, 29.3)
	near(t, "battery temp", inv.BatteryTempC, 27)
	near(t, "feed-in (import -> negative)", inv.GridPowerW, -1200)
	near(t, "load", inv.LoadPowerW, 950)
	near(t, "PV total", inv.PVPowerW, 3100)
	near(t, "PV today", inv.Today.PVEnergyKWh, 15.3)
	near(t, "import today", inv.Today.GridImportKWh, 2.7)
	near(t, "PV total energy", inv.Totals.PVEnergyKWh, 4321)
	for _, want := range []string{"grid over-voltage", "bus over-voltage (hardware)", "battery fault word 1 = 0x0004"} {
		if !hasFault(inv, want) {
			t.Errorf("faults %v: missing %q", inv.Faults, want)
		}
	}
}

func TestGoodwePoll(t *testing.T) {
	m := map[uint16]uint16{
		0x0220: 0, 0x0221: 0, 0x0224: 0, 0x0225: 4321,
		0x0226: 3600, 0x0227: 3500, 0x0228: 72, 0x0229: 70,
		0x022A: 2301, 0x022B: 2299, 0x022C: 2305, 0x022D: 71, 0x022E: 70, 0x022F: 72, 0x0230: 5001,
		0x0233: 4900, 0x0234: 1, 0x0235: 455, 0x0236: 187,
	}
	m[0x0223] = uint16(98765 & 0xFFFF)
	m[0x0222] = uint16(98765 >> 16)
	ascii(m, 0x0200, "5010KDTU00A1B2C3")
	inv := pollInv(t, newGoodwe(&modbus.Client{P: fakeSlave(3, m, nil)}, 1, false))
	if inv.State != "normal" || len(inv.GridPhases) != 3 || inv.SerialNo != "5010KDTU00A1B2C3" {
		t.Errorf("state %q phases %d serial %q", inv.State, len(inv.GridPhases), inv.SerialNo)
	}
	near(t, "feed-in", inv.GridPowerW, 4900)
	near(t, "total energy", inv.Totals.PVEnergyKWh, 9876.5)
	near(t, "today", inv.Today.PVEnergyKWh, 18.7)
	if inv.BatteryVoltageV != nil {
		t.Error("grid-tie inverter has no battery")
	}
}

func TestGoodweMTPoll(t *testing.T) {
	m := map[uint16]uint16{
		0x0300: 6000, 0x0301: 5800, 0x0302: 90, 0x0303: 85,
		0x0304: 2300, 0x0305: 2301, 0x0306: 2302, 0x0307: 150, 0x0308: 151, 0x0309: 149, 0x030A: 5000,
		0x030D: 34464, 0x030E: 1, 0x030F: 512, 0x0310: 0, 0x0311: 0x0010,
		0x0312: 0, 0x0313: 5000, 0x031C: 6500, 0x0320: 321,
		0x0352: 1, 0x0353: 34464, // 100000 W
		0x0357: 5900, 0x0359: 80,
	}
	inv := pollInv(t, newGoodwe(&modbus.Client{P: fakeSlave(3, m, nil)}, 1, true))
	near(t, "full feed-in power", inv.OutputPowerW, 100000)
	if len(inv.PV) != 3 || inv.PV[2].VoltageV != 590 {
		t.Errorf("pv = %+v", inv.PV)
	}
	if !hasFault(inv, "0x00000010") {
		t.Errorf("faults %v", inv.Faults)
	}
}

func TestSolaxPoll(t *testing.T) {
	in := map[uint16]uint16{
		0x0000: 2305, 0x0001: neg16(-32), 0x0002: neg16(-700), 0x0007: 5003,
		0x0003: 3800, 0x0004: 3700, 0x0005: 55, 0x0006: 50, 0x000A: 2090, 0x000B: 1850,
		0x0009: 2, 0x0014: 520, 0x0015: neg16(-150), 0x0016: neg16(-780), 0x0017: 1, 0x0018: 26,
		0x0019: 0, 0x001A: 0, 0x001C: 81, 0x0024: 500, 0x0025: 600,
		0x0040: 0, 0x004C: 2300, 0x004E: 300, 0x0050: 54, 0x0052: 1000, 0x0053: 1,
		0x0048: 50000, 0x004A: 12000,
		0x0091: 33, 0x0092: 900, 0x0098: 450, 0x009A: 210,
		0x00BA: 285, 0x00BB: 251, 0x00BF: 98,
	}
	h := map[uint16]uint16{}
	ascii(h, 0x0000, "H47522ZHENGWEN")
	inv := pollInv(t, newSolax(&modbus.Client{P: fakeTwo(h, in)}, 1))
	if inv.State != "normal" || inv.ChargeState != "discharging" || inv.SerialNo != "H47522ZHENGWEN" {
		t.Errorf("state %q charge %q serial %q", inv.State, inv.ChargeState, inv.SerialNo)
	}
	near(t, "grid power", inv.GridPowerW, -700)
	near(t, "battery A", inv.BatteryCurrentA, -15)
	near(t, "battery power (V x I)", inv.BatteryPowerW, -780)
	near(t, "BMS charge limit", inv.BMSChargeLimitA, 50)
	near(t, "meter export total", inv.Totals.GridExportKWh, 500)
	near(t, "meter import total", inv.Totals.GridImportKWh, 120)
	near(t, "meter import today", inv.Today.GridImportKWh, 2.1)
	near(t, "SOH", inv.BatterySOHPct, 98)
	if inv.TempsC["battery highest"] != 28.5 {
		t.Errorf("temps %v", inv.TempsC)
	}
}

func TestMustPoll(t *testing.T) {
	h := map[uint16]uint16{
		25201: 3, 25205: 529, 25206: 2300, 25207: 2310, 25208: 3900,
		25210: 45, 25211: 30, 25212: 40, 25213: 900, 25214: neg16(-650), 25215: 870, 25216: 18,
		25225: 5000, 25226: 5001, 25233: 41, 25234: 52, 25235: 39,
		25245: 1, 25246: 2345, // 1234.5 kWh
		25249: 0, 25250: 1500,
		25261: 1 << 3, 25265: 1 << 4,
		25273: neg16(-1060), 25274: neg16(-20),
		15201: 2, 15203: 1, 15205: 1500, 15207: 250, 15208: 1300, 15209: 44, 15217: 2, 15218: 15,
	}
	inv := pollInv(t, newMust(&modbus.Client{P: fakeSlave(3, h, nil)}, 1))
	if inv.State != "grid-tie" || inv.ChargeState != "absorb" {
		t.Errorf("state %q charge %q", inv.State, inv.ChargeState)
	}
	near(t, "battery V", inv.BatteryVoltageV, 52.9)
	near(t, "battery A", inv.BatteryCurrentA, -20)
	near(t, "grid power", inv.GridPowerW, -650)
	near(t, "charge energy", inv.Totals.BatteryChargeKWh, 1234.5)
	near(t, "import", inv.Totals.GridImportKWh, 150)
	near(t, "PV energy", inv.Totals.PVEnergyKWh, 2001.5)
	if inv.BatterySOCPct != nil {
		t.Error("no SOC in this map")
	}
	if len(inv.PV) != 1 || inv.PV[0].PowerW != 1300 || inv.PV[0].VoltageV != 150 {
		t.Errorf("pv = %+v", inv.PV)
	}
	if !hasFault(inv, "battery voltage too low") || !hasFault(inv, "overload") {
		t.Errorf("faults %v", inv.Faults)
	}
}

func TestMustWithoutCharger(t *testing.T) {
	f := fakeSlave(3, map[uint16]uint16{25201: 2}, map[uint16]bool{15201: true})
	m := newMust(&modbus.Client{P: f}, 1)
	inv := pollInv(t, m)
	if inv.State != "off-grid" || inv.PV != nil || !m.skipCharger {
		t.Errorf("inv %+v skip %v", inv, m.skipCharger)
	}
}

func TestGrowattSPHPoll(t *testing.T) {
	in := map[uint16]uint16{
		1: 0, 2: 45000, // 4500.0 W
		3: 3600, 4: 70, 5: 0, 6: 25000, 7: 3500, 8: 60, 9: 0, 10: 20000,
		35: 0, 36: 38000, 37: 5001, 38: 2302, 39: 165,
		53: 0, 54: 123, 57: 0, 58: 7200, // 1 hour
		59: 0, 60: 80, 63: 0, 64: 70, 91: 0, 92: 54321,
		93: 432, 94: 401, 95: 389, 105: 0,
		1000: 5, 1009: 0, 1010: 0, 1011: 0, 1012: 15360, // charging 1536 W
		1013: 512, 1014: 67, 1021: 0, 1022: 5000, 1029: 0, 1030: 0, 1037: 0, 1038: 27000, 1040: 255,
		1044: 0, 1045: 31, 1048: 0, 1049: 0, 1056: 0, 1057: 45, 1062: 0, 1063: 9876, 1068: 2300, 1080: 12,
	}
	inv := pollInv(t, newGrowatt(&modbus.Client{P: fakeSlave(4, in, nil)}, 1, false))
	if inv.State != "PV + battery online" || len(inv.PV) != 2 || len(inv.GridPhases) != 1 {
		t.Errorf("state %q pv %d phases %d", inv.State, len(inv.PV), len(inv.GridPhases))
	}
	near(t, "PV total", inv.PVPowerW, 4500)
	near(t, "battery V", inv.BatteryVoltageV, 51.2)
	near(t, "battery A (derived)", inv.BatteryCurrentA, 30)
	near(t, "grid power (import -> negative)", inv.GridPowerW, -500)
	near(t, "load", inv.LoadPowerW, 2700)
	near(t, "PV today (sum of inputs)", inv.Today.PVEnergyKWh, 15)
	near(t, "work hours", inv.Totals.InverterHours, 1)
	near(t, "load total", inv.Totals.LoadEnergyKWh, 987.6)
	if inv.TempsC["inverter"] != 43.2 {
		t.Errorf("temps %v", inv.TempsC)
	}
}

func TestGrowattTLXPoll(t *testing.T) {
	in := map[uint16]uint16{
		3000: 0x0501, 3001: 0, 3002: 30000, 3003: 3700, 3004: 80, 3005: 0, 3006: 30000,
		3023: 0, 3024: 28000, 3025: 4999, 3026: 2298, 3027: 120,
		3041: 0, 3042: 0, 3043: 0, 3044: 9000, 3045: 0, 3046: 19000,
		3083: 0, 3084: 222, 3053: 0, 3054: 7777, 3093: 400,
		3166: 1<<8 | 1, 3169: 5150, 3170: 182, 3171: 58, 3176: 241, 3178: 0, 3179: 0, 3180: 0, 3181: 9400,
		3129: 0, 3130: 48,
	}
	inv := pollInv(t, newGrowatt(&modbus.Client{P: fakeSlave(4, in, nil)}, 1, true))
	if inv.State != "normal (PV + battery online)" {
		t.Errorf("state %q", inv.State)
	}
	near(t, "export", inv.GridPowerW, 900)
	near(t, "load", inv.LoadPowerW, 1900)
	near(t, "PV today", inv.Today.PVEnergyKWh, 22.2)
	near(t, "battery V", inv.BatteryVoltageV, 51.5)
	near(t, "battery A (charging)", inv.BatteryCurrentA, 18.2)
	near(t, "SOC", inv.BatterySOCPct, 58)
	near(t, "charge today", inv.Today.BatteryChargeKWh, 4.8)
}

func TestGrowattTLXWithoutBattery(t *testing.T) {
	g := newGrowatt(&modbus.Client{P: fakeSlave(4, map[uint16]uint16{3000: 1}, map[uint16]bool{3125: true})}, 1, true)
	inv := pollInv(t, g)
	if inv.BatteryVoltageV != nil || !g.skipBattery {
		t.Errorf("battery %v skip %v", inv.BatteryVoltageV, g.skipBattery)
	}
}

func pollGen(t *testing.T, p GeneratorPoller) model.Generator {
	t.Helper()
	var g model.Generator
	if err := p.Poll(&g); err != nil {
		t.Fatal(err)
	}
	if !g.Ready() {
		t.Fatal("not ready after a good poll")
	}
	g.Finish()
	return g
}

func TestDeepseaPoll(t *testing.T) {
	m := map[uint16]uint16{
		1024: 350, 1025: 85, 1026: neg16(-5), 1027: 72, 1028: 278, 1029: 254, 1030: 1500, 1031: 500,
		// 32-bit values high word first: the order is learnt from L1-N.
		1032: 0, 1033: 2301, 1034: 0, 1035: 2299, 1036: 0, 1037: 2304,
		1038: 0, 1039: 3990, 1040: 0, 1041: 3985, 1042: 0, 1043: 3992,
		1044: 0, 1045: 1205, 1046: 0, 1047: 1198, 1048: 0, 1049: 1210,
		1052: 0, 1053: 27000, 1054: 0, 1055: 26500, 1056: 0, 1057: 27500,
		1059: 499, 1060: 0, 1061: 2310,
		2048: 8, 2049: 0x2111, 2050: 0x1111,
	}
	g := pollGen(t, newDeepsea(&modbus.Client{P: fakeSlave(3, m, nil)}, 1))
	near(t, "oil kPa", g.OilPressureKPa, 350)
	near(t, "oil temp (signed)", g.OilTempC, -5)
	near(t, "battery V", g.BatteryVoltageV, 25.4)
	near(t, "frequency", g.FrequencyHz, 50)
	near(t, "L1 voltage", g.VoltageV, 230.1)
	near(t, "L1 current", g.CurrentA, 120.5)
	near(t, "total power", g.PowerW, 81000)
	near(t, "mains voltage", g.MainsVoltageV, 231)
	if len(g.Phases) != 3 || len(g.LineVoltagesV) != 3 || g.LineVoltagesV[0] != 399 {
		t.Errorf("phases %+v line %v", g.Phases, g.LineVoltagesV)
	}
	if g.AlarmsRaw != "21111111" || g.Class != "generator" {
		t.Errorf("alarms %q class %q", g.AlarmsRaw, g.Class)
	}
}

func TestDeepseaLowWordFirstAndBadSensor(t *testing.T) {
	m := map[uint16]uint16{
		1024: 0xFFFF, 1025: 0x7FFF, 1031: 500, // sensors out of range: not reported
		1032: 2301, 1033: 0, 1044: 1205, 1045: 0,
		1052: 27000, 1053: 0,
	}
	g := pollGen(t, newDeepsea(&modbus.Client{P: fakeSlave(3, m, map[uint16]bool{2048: true})}, 1))
	if g.OilPressureKPa != nil || g.CoolantTempC != nil {
		t.Errorf("out-of-range sensors reported: %v %v", g.OilPressureKPa, g.CoolantTempC)
	}
	near(t, "L1 voltage (low word first)", g.VoltageV, 230.1)
	near(t, "power (low word first)", g.PowerW, 27000)
	if len(g.Phases) != 1 {
		t.Errorf("single-phase set: %+v", g.Phases)
	}
}

func TestDatakomPoll(t *testing.T) {
	m := map[uint16]uint16{
		10240: 0, 10241: 2305, 10246: 0, 10247: 2298, 10248: 0, 10249: 2301, 10250: 0, 10251: 2300,
		10258: 0, 10259: 3982, 10270: 0, 10271: 1504, 10272: 0, 10273: 1490, 10274: 0, 10275: 1510,
		10292: 0, 10293: 0, 10294: 0, 10295: 1054, // 105.4 kW
		10310: 0, 10311: 312, 10326: 0, 10327: 1100, 10335: 9, 10338: 5000, 10339: 4998, 10341: 2612,
		10361: 42, 10362: 815, 10363: 655, 10364: 902, 10376: 1502,
		10504: 0x0004,
		10604: 13, 10605: 1, 10610: 2, 10611: 58,
		10616: 0, 10617: 321, 10622: 0, 10623: 123456 & 0xFFFF, 10628: 0, 10629: 54321,
	}
	m[10622] = uint16(123456 >> 16)
	g := pollGen(t, newDatakom(&modbus.Client{P: fakeSlave(3, m, nil)}, 1))
	if g.State != "master genset on load" || g.Mode != "auto" || g.Version != "hw 2, sw 58" {
		t.Errorf("state %q mode %q version %q", g.State, g.Mode, g.Version)
	}
	near(t, "L1 voltage", g.VoltageV, 229.8)
	near(t, "power", g.PowerW, 105400)
	near(t, "PF", g.PowerFactor, 0.9)
	near(t, "frequency", g.FrequencyHz, 49.98)
	near(t, "battery V", g.BatteryVoltageV, 26.12)
	near(t, "oil kPa", g.OilPressureKPa, 420)
	near(t, "coolant", g.CoolantTempC, 81.5)
	near(t, "rpm", g.EngineRPM, 1502)
	near(t, "run hours", g.Totals.RunHours, 1234.56)
	near(t, "energy", g.Totals.EnergyKWh, 5432.1)
	near(t, "starts", g.Totals.Starts, 321)
	near(t, "mains voltage", g.MainsVoltageV, 230.5)
	if !strings.HasPrefix(g.AlarmsRaw, "0004") {
		t.Errorf("alarms %q", g.AlarmsRaw)
	}
}

func TestDatakomOddPowerFactor(t *testing.T) {
	if pf10(95) != nil { // 9.5: a x100 value read as x10 is not reported
		t.Error("PF outside -1..1 must be nil")
	}
	near(t, "PF", pf10(neg16(-8)), -0.8)
}

func TestCheckDeviceGenerator(t *testing.T) {
	if err := CheckDevice("generator", "deepsea"); err != nil {
		t.Error(err)
	}
	if err := CheckDevice("inverter", "datakom"); err == nil || !strings.Contains(err.Error(), "-device generator") {
		t.Errorf("kind hint: %v", err)
	}
	if err := CheckDevice("generator", "pacemodbus"); err == nil || !strings.Contains(err.Error(), "-device battery") {
		t.Errorf("kind hint: %v", err)
	}
	if err := CheckDevice("", "deye"); err == nil {
		t.Error("device kind is required")
	}
}
