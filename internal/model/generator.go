package model

// Generator is the normalized state of a generator set, as its controller
// reports it. Like Battery and Inverter, a field the controller does not report
// stays nil and is omitted from the JSON.
type Generator struct {
	Device    string `json:"device"`
	Class     string `json:"class"`
	Protocol  string `json:"protocol"`
	TS        int64  `json:"ts"`
	Stale     bool   `json:"stale"`
	BusErrors uint64 `json:"bus_errors"` // failed polls

	State     string `json:"state,omitempty"` // controller's running state, e.g. "cranking"
	StateCode *int   `json:"state_code,omitempty"`
	Mode      string `json:"mode,omitempty"` // stop, auto, manual, test

	// Generator output. VoltageV and CurrentA are phase L1 (the only phase of a
	// single-phase set); Phases holds every phase the controller reports.
	VoltageV      *float64  `json:"voltage_v,omitempty"` // L1-N
	FrequencyHz   *float64  `json:"frequency_hz,omitempty"`
	CurrentA      *float64  `json:"current_a,omitempty"` // L1
	PowerW        *float64  `json:"power_w,omitempty"`   // total active power
	ReactiveVAr   *float64  `json:"reactive_power_var,omitempty"`
	ApparentVA    *float64  `json:"apparent_power_va,omitempty"`
	PowerFactor   *float64  `json:"power_factor,omitempty"`
	Phases        []ACPhase `json:"phases,omitempty"`
	PhasePowerW   []float64 `json:"phase_power_w,omitempty"`
	LineVoltagesV []float64 `json:"line_voltages_v,omitempty"` // L1-L2, L2-L3, L3-L1

	// Mains (grid) as measured by the controller.
	MainsVoltageV    *float64  `json:"mains_voltage_v,omitempty"` // L1-N
	MainsFrequencyHz *float64  `json:"mains_frequency_hz,omitempty"`
	MainsPhases      []ACPhase `json:"mains_phases,omitempty"`
	MainsPowerW      *float64  `json:"mains_power_w,omitempty"`

	// Engine.
	EngineRPM         *float64 `json:"engine_rpm,omitempty"`
	OilPressureKPa    *float64 `json:"oil_pressure_kpa,omitempty"`
	CoolantTempC      *float64 `json:"coolant_temp_c,omitempty"`
	OilTempC          *float64 `json:"oil_temp_c,omitempty"`
	FuelLevelPct      *float64 `json:"fuel_level_pct,omitempty"`
	BatteryVoltageV   *float64 `json:"battery_voltage_v,omitempty"` // engine starter battery
	ChargeAltVoltageV *float64 `json:"charge_alternator_voltage_v,omitempty"`

	// Counters kept by the controller.
	Totals *GeneratorTotals `json:"totals,omitempty"`

	// Alarm words as read, in hex (meaning per the controller's alarm table).
	AlarmsRaw string `json:"alarms_raw,omitempty"`

	Version string `json:"version,omitempty"`
}

// GeneratorTotals are the controller's accumulated counters. Nil = not reported.
type GeneratorTotals struct {
	EnergyKWh *float64 `json:"energy_kwh,omitempty"`
	RunHours  *float64 `json:"run_hours,omitempty"`
	Starts    *float64 `json:"starts,omitempty"`
}

// Ready reports whether a poll has succeeded (every generator driver reads the
// frequency in its core block).
func (g *Generator) Ready() bool { return g.FrequencyHz != nil }

// Finish fills in the derived values before publication.
func (g *Generator) Finish() { g.Class = "generator" }
