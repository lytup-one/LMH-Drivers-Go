package rs485

// wordOrder is the order of the two registers of a 32-bit value. Some register
// maps (DeepSea, Datakom) do not say which comes first; learn finds out from a
// register pair that holds a value below 65536 (a voltage in 0.1 V), whose
// high word must be zero.
type wordOrder int

const (
	orderUnknown wordOrder = iota
	orderHighFirst
	orderLowFirst
)

// learn sets the order from the pair a (lower address), b, once.
func (o *wordOrder) learn(a, b uint16) {
	if *o != orderUnknown {
		return
	}
	switch {
	case a == 0 && b != 0:
		*o = orderHighFirst
	case b == 0 && a != 0:
		*o = orderLowFirst
	}
}

// u32 combines the pair a (lower address), b; high word first until learnt.
func (o wordOrder) u32(a, b uint16) uint32 {
	if o == orderLowFirst {
		return uint32(b)<<16 | uint32(a)
	}
	return uint32(a)<<16 | uint32(b)
}

func (o wordOrder) s32(a, b uint16) float64 { return float64(int32(o.u32(a, b))) }
