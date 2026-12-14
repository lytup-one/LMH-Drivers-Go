package rs485

import (
	"strings"
	"testing"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
	"lmhcan/internal/serialport"
)

// fakeSolis answers function-4 reads from a register map keyed by the full
// 33xxx address. Function 3 gets "illegal function"; addresses in reject get
// "illegal data address".
func fakeSolis(regs map[uint16]uint16, reject map[uint16]bool) (*serialport.Fake, *[]uint16) {
	var asked []uint16
	f := &serialport.Fake{Respond: func(req []byte) []byte {
		fn, slave, start, count, ok := modbus.ParseRequestFn(req)
		if !ok || slave != 1 {
			return nil
		}
		if fn != 0x04 {
			return modbus.BuildExceptionFn(fn, slave, 1)
		}
		asked = append(asked, start)
		if reject[start] {
			return modbus.BuildExceptionFn(fn, slave, 2)
		}
		out := make([]uint16, count)
		for i := range out {
			out[i] = regs[start+uint16(i)]
		}
		return modbus.BuildReplyFn(fn, slave, out)
	}}
	return f, &asked
}

func solisSample() map[uint16]uint16 {
	m := map[uint16]uint16{
		33049: 3500, 33050: 85, 33051: 3400, 33052: 80,
		33071: 7500, 33073: 2301, 33074: 2305, 33075: 2298, 33076: 52, 33077: 50, 33078: 51,
		33079: 0xFFFF, 33080: 0xFC18, // -1000 W
		33093: 452, 33094: 5001, 33095: 3,
		33119: 1 << 1, 33121: 1 | 1<<8 | 1<<12,
		33133: 512, 33134: 100, 33135: 1, // 51.2 V, 10.0 A discharging
		33137: 2301, 33138: 10, 33139: 88, 33140: 99, 33143: 500, 33144: 450,
		33147: 800, 33148: 100, 33151: 0xFFFF, 33152: 0xFF9C, // -100 W
		33153: 2302, 33154: 11, 33155: 2299, 33156: 12,
		33029: 0, 33030: 1234, 33035: 125,
		33161: 0, 33162: 300, 33163: 15,
		33165: 0, 33166: 280, 33167: 12,
		33169: 1, 33170: 0, 33171: 40, // 65536 kWh
		33173: 0, 33174: 77, 33175: 31,
		33177: 0, 33178: 900, 33179: 64,
		33000: 0x70, 33001: 0x0011, 33002: 0x0022, 33003: 0x0003,
	}
	for i, c := range []string{"AB", "CD", "12", "34"} {
		m[33004+uint16(i)] = uint16(c[0])<<8 | uint16(c[1])
	}
	return m
}

func near(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s: not reported, want %v", name, want)
		return
	}
	if d := *got - want; d > 0.001 || d < -0.001 {
		t.Errorf("%s = %v, want %v", name, *got, want)
	}
}

func TestSolisPoll(t *testing.T) {
	f, _ := fakeSolis(solisSample(), nil)
	var inv model.Inverter
	if err := newSolis(&modbus.Client{P: f}, 1).Poll(&inv); err != nil {
		t.Fatal(err)
	}
	inv.Finish()
	if !inv.Ready() {
		t.Fatal("not ready")
	}
	near(t, "battery V", inv.BatteryVoltageV, 51.2)
	near(t, "battery A", inv.BatteryCurrentA, -10)
	near(t, "battery W", inv.BatteryPowerW, -512)
	near(t, "soc", inv.BatterySOCPct, 88)
	near(t, "soh", inv.BatterySOHPct, 99)
	near(t, "bms charge limit", inv.BMSChargeLimitA, 50)
	near(t, "bms discharge limit", inv.BMSDischargeLimitA, 45)
	near(t, "load", inv.LoadPowerW, 800)
	near(t, "backup load", inv.BackupLoadPowerW, 100)
	near(t, "grid power", inv.GridPowerW, -100)
	near(t, "output power", inv.OutputPowerW, -1000)
	near(t, "freq", inv.GridFrequencyHz, 50.01)
	near(t, "bus", inv.BusVoltageV, 750)
	if inv.State != "generating" || *inv.StateCode != 3 {
		t.Errorf("state %q %v", inv.State, inv.StateCode)
	}
	if len(inv.PV) != 2 || inv.PV[0].VoltageV != 350 || inv.PV[0].CurrentA != 8.5 || inv.PV[0].PowerW != 2975 {
		t.Errorf("pv %+v", inv.PV)
	}
	near(t, "pv power", inv.PVPowerW, 2975+2720)
	if len(inv.GridPhases) != 3 || inv.GridPhases[1].VoltageV != 230.5 || inv.GridPhases[2].CurrentA != 5.1 {
		t.Errorf("grid phases %+v", inv.GridPhases)
	}
	if len(inv.BackupPhases) != 3 || inv.BackupPhases[0].VoltageV != 230.1 || inv.BackupPhases[2].CurrentA != 1.2 {
		t.Errorf("backup phases %+v", inv.BackupPhases)
	}
	if inv.TempsC["inverter"] != 45.2 {
		t.Errorf("temps %v", inv.TempsC)
	}
	if inv.BatteryTempC != nil {
		t.Error("battery temp reported without a lead-acid sensor")
	}
	if len(inv.Faults) != 1 || inv.Faults[0] != "DC bus over-voltage" {
		t.Errorf("faults %v", inv.Faults)
	}
	if got := strings.Join(inv.StatusFlags, ","); got != "normal operation,load status,fan fault (warning)" {
		t.Errorf("status flags %q", got)
	}
	near(t, "total pv", inv.Totals.PVEnergyKWh, 1234)
	near(t, "today pv", inv.Today.PVEnergyKWh, 12.5)
	near(t, "total charge", inv.Totals.BatteryChargeKWh, 300)
	near(t, "today charge", inv.Today.BatteryChargeKWh, 1.5)
	near(t, "total discharge", inv.Totals.BatteryDischargeKWh, 280)
	near(t, "total import", inv.Totals.GridImportKWh, 65536)
	near(t, "today import", inv.Today.GridImportKWh, 4)
	near(t, "total export", inv.Totals.GridExportKWh, 77)
	near(t, "today export", inv.Today.GridExportKWh, 3.1)
	near(t, "total load", inv.Totals.LoadEnergyKWh, 900)
	near(t, "today load", inv.Today.LoadEnergyKWh, 6.4)
	if inv.SerialNo != "ABCD1234" || inv.ModelCode == nil || *inv.ModelCode != 0x70 ||
		inv.Version != "dsp 0x0011, hmi 0x0022, protocol 0x0003" {
		t.Errorf("identity %q %v %q", inv.SerialNo, inv.ModelCode, inv.Version)
	}
}

func TestSolisChargingAndNoBMS(t *testing.T) {
	m := solisSample()
	m[33135] = 0
	m[33143], m[33144] = 0, 0
	m[33096] = 255 // lead-acid battery sensor, 25.5 C
	m[33095] = 0x1004
	m[33119] = 1 << 15 // reserved bit
	f, _ := fakeSolis(m, nil)
	var inv model.Inverter
	if err := newSolis(&modbus.Client{P: f}, 1).Poll(&inv); err != nil {
		t.Fatal(err)
	}
	inv.Finish()
	near(t, "battery A", inv.BatteryCurrentA, 10)
	near(t, "battery W", inv.BatteryPowerW, 512)
	if inv.BMSChargeLimitA != nil || inv.BMSDischargeLimitA != nil {
		t.Error("limits reported with no BMS")
	}
	near(t, "battery temp", inv.BatteryTempC, 25.5)
	if !strings.Contains(inv.State, "0x1004") {
		t.Errorf("state %q", inv.State)
	}
	if len(inv.Faults) != 1 || inv.Faults[0] != "fault word 4 bit 15" {
		t.Errorf("faults %v", inv.Faults)
	}
}

func TestSolisBackupVoltageScale(t *testing.T) {
	m := solisSample()
	m[33137], m[33153], m[33155] = 23010, 23020, 22990 // 0.01 V resolution
	f, _ := fakeSolis(m, nil)
	var inv model.Inverter
	if err := newSolis(&modbus.Client{P: f}, 1).Poll(&inv); err != nil {
		t.Fatal(err)
	}
	if inv.BackupPhases[0].VoltageV != 230.1 || inv.BackupPhases[2].VoltageV != 229.9 {
		t.Errorf("backup %+v", inv.BackupPhases)
	}
}

func TestSolisPVStringsAppearWhenSeen(t *testing.T) {
	m := solisSample()
	f, _ := fakeSolis(m, nil)
	s := newSolis(&modbus.Client{P: f}, 1)
	var inv model.Inverter
	m[33053], m[33054] = 3000, 40
	if err := s.Poll(&inv); err != nil {
		t.Fatal(err)
	}
	if len(inv.PV) != 3 {
		t.Fatalf("pv %+v", inv.PV)
	}
	m[33053], m[33054] = 0, 0 // night: the input stays listed
	if err := s.Poll(&inv); err != nil {
		t.Fatal(err)
	}
	if len(inv.PV) != 3 {
		t.Errorf("pv3 disappeared: %+v", inv.PV)
	}
}

func TestSolisRejectedBlocksAreNotAskedAgain(t *testing.T) {
	f, asked := fakeSolis(solisSample(), map[uint16]bool{33161: true, 33029: true})
	s := newSolis(&modbus.Client{P: f}, 1)
	var inv model.Inverter
	for n := 0; n < 3; n++ {
		if err := s.Poll(&inv); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []uint16{33161, 33029} {
		cnt := 0
		for _, x := range *asked {
			if x == a {
				cnt++
			}
		}
		if cnt != 1 {
			t.Errorf("address %d asked %d times", a, cnt)
		}
	}
	if inv.Totals.BatteryChargeKWh != nil || inv.Totals.PVEnergyKWh != nil {
		t.Error("energy reported from rejected blocks")
	}
	if inv.SerialNo != "ABCD1234" {
		t.Error("identity lost")
	}
}

func TestSolisNoReplyAndWrongSlave(t *testing.T) {
	f, _ := fakeSolis(solisSample(), nil)
	var inv model.Inverter
	if err := newSolis(&modbus.Client{P: f}, 5).Poll(&inv); err == nil {
		t.Error("wrong slave answered")
	}
	f2, _ := fakeSolis(nil, map[uint16]bool{33049: true})
	if err := newSolis(&modbus.Client{P: f2}, 1).Poll(&inv); err == nil {
		t.Error("exception on a required block was ignored")
	}
}

func TestSolisRegistered(t *testing.T) {
	i, err := LookupInverter("solis")
	if err != nil || i.DefaultBaud != 9600 || i.DefaultSlave != 1 || i.New == nil {
		t.Fatalf("%+v %v", i, err)
	}
	if err := CheckDevice("battery", "solis"); err == nil || !strings.Contains(err.Error(), "-device inverter") {
		t.Errorf("battery pairing accepted: %v", err)
	}
	if err := CheckDevice("inverter", "solis"); err != nil {
		t.Error(err)
	}
}
