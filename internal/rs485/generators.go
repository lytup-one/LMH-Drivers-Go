package rs485

import (
	"fmt"
	"sort"
	"strings"

	"lmhcan/internal/modbus"
	"lmhcan/internal/model"
	"lmhcan/internal/protocol"
	"lmhcan/internal/serialport"
)

// GeneratorPoller reads one complete set of values from a generator
// controller into g. It returns an error when the controller did not answer or
// answered badly.
type GeneratorPoller interface {
	Poll(g *model.Generator) error
}

// GeneratorInfo describes one registered RS485 generator-controller protocol.
type GeneratorInfo struct {
	Name         string
	Level        protocol.Level
	Note         string
	DefaultBaud  int
	DefaultSlave int
	New          func(p serialport.Port, slave byte) GeneratorPoller
}

var generators = []GeneratorInfo{
	{Name: "deepsea", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "DeepSea (DSE) controllers, GenComm page 4 (1024..1103): engine (oil pressure, temperatures, fuel, speed, battery), generator and mains voltages, currents, power, frequency; alarm words raw; no state or run hours in the map; from the DSE 86xx register list, not yet run on a real controller",
		New:  func(p serialport.Port, slave byte) GeneratorPoller { return newDeepsea(&modbus.Client{P: p}, slave) }},
	{Name: "datakom", Level: protocol.Unverified, DefaultBaud: 9600, DefaultSlave: 1,
		Note: "Datakom D-500 / D-700: generator and mains voltages, currents, power (read as kW x10), power factor, frequency, engine, status, mode, run hours, energy, alarm bits raw; from the D-500 manual's register shortlist, not yet run on a real controller",
		New:  func(p serialport.Port, slave byte) GeneratorPoller { return newDatakom(&modbus.Client{P: p}, slave) }},
}

// LookupGenerator finds an RS485 generator-controller protocol by name.
func LookupGenerator(name string) (GeneratorInfo, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, g := range generators {
		if g.Name == n {
			return g, nil
		}
	}
	names := make([]string, 0, len(generators))
	for _, g := range generators {
		names = append(names, g.Name)
	}
	sort.Strings(names)
	return GeneratorInfo{}, fmt.Errorf("unknown RS485 generator protocol %q (known: %s)", name, strings.Join(names, ", "))
}

// AllGenerators returns every RS485 generator protocol in display order.
func AllGenerators() []GeneratorInfo { return append([]GeneratorInfo(nil), generators...) }
