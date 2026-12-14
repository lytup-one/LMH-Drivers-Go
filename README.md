# lmh-can

Battery and inverter monitor for the LMH edge device (Seeed reComputer Industrial R21xx). It reads a BMS over CAN or RS485, and an inverter over RS485, decodes it into a typed, normalized state, and publishes JSON to MQTT.

```
BESS / inverter  ->  LMH (lmh-can)  ->  MQTT  ->  backend  ->  PostgreSQL  ->  EMS
```

- **CAN is receive only**: the driver never transmits on the bus.
- **RS485 is request / response**: the LMH is the master and polls. It sends Modbus (or protocol-specific) *read* requests only; it never writes a register. `sniff` is receive only.
- Standard library only, including a small built-in MQTT client. One static binary; cross-compiles for `linux/arm64`.
- Two device kinds, kept completely separate: **battery** (CAN or RS485) and **inverter** (RS485 only). Each has its own protocol list. Generators are not implemented.

## Contents

1. [Status](#status)
2. [Protocols](#protocols)
3. [RS485: wiring and bench tools](#rs485-wiring-and-bench-tools)
4. [RS485 battery protocols](#rs485-battery-protocols)
5. [RS485 inverter protocols](#rs485-inverter-protocols)
6. [Capturing an unsupported protocol](#capturing-an-unsupported-protocol)
7. [CAN](#can)
8. [First-time setup and running](#first-time-setup-and-running)
9. [Config](#config)
10. [MQTT](#mqtt)
11. [LMH agent](#lmh-agent)
12. [Layout](#layout)
13. [Limitations](#limitations)

## Status

Every protocol carries one of four levels. `lmh-can protocols` prints them.

| Level | Meaning |
|---|---|
| **verified** | Compared live against the vendor tool or an independent reader |
| **captured** | Decoder written from, and tested against, replies of the real device in that mode; values cross-checked with the device's other readings. No live comparison with an inverter / vendor tool of that brand |
| **unverified** | Implemented from a vendor document; never run against a real device |
| **unsupported** | No specification or capture yet. Selecting it is an error; no layout is guessed |

**Tested:** `go vet` and `go test -race ./...` pass. The tests include the real captures (CAN frames of a LYTVOLT S15000 in every CAN mode it offers, and RS485 replies from the same BMS in the Pylon, WOW, Voltronic and Luxpower modes). The RS485 battery protocols were run on the real BMS through an FT232 USB-RS485 adapter on the LMH (`/dev/ttyUSB4`). The serial code and the `poll` / `run` paths are also exercised on a pseudo-terminal against fake devices.

**Not tested on hardware yet:** the SocketCAN reader on the LMH, the CAN interface check (parses `ip -details -json`), the systemd units, the built-in MQTT client against a real broker, `run` with an `rs485` section, and the whole inverter and generator classes (every inverter and generator-controller protocol is written from a vendor or third-party document and has only talked to a fake device). Run `lmh-can run -stdout` on the LMH first.

## Protocols

### CAN (battery)

Names are the BMS's own CAN protocol names; `jin_lang`, `senergyinv` and `tbb_lithium` are accepted as aliases.

| Level | Protocols |
|---|---|
| verified (compared live with PbmsTools) | pylontech |
| captured | goodwe, growatt, studer, srd, victron, victron23, luxpower, schneider, sma, sofar, pv, jinlang, senergy, tbb, megarevo |
| unsupported | deye, gigacity, afore, sorotec, must, solis |

"Captured" CAN dialects had no vendor specification: frame meanings were worked out from the capture and cross-checked against the battery (all 14 agree on voltage, current, SOC, temperature and limits; Growatt and Schneider cycle counts match the RS485 reading; Schneider's pack serial equals the RS485 serial). Fields that could not be identified are left undecoded; alarm and protection bits are reported raw.

Frames not decoded, per protocol (visible with `lmh-can replay`):

| Protocol | Not decoded |
|---|---|
| goodwe, studer | 0x371, 0x380, 0x381 |
| growatt | 0x312, 0x320, 0x323 |
| victron | 0x370, 0x372, 0x374-0x377 |
| victron23 | 0x360, 0x370-0x372, 0x374-0x378, 0x37A-0x37F, 0x380, 0x381 |
| schneider | 0x320, 0x325, 0x333 |
| sma | 0x35B |
| sofar, pv | 0x30F |
| jinlang | 0x71C |

Notes from the captures: the old tool's Studer frames (0xB0/0xC0/0xC1) do not appear, this BMS sends Goodwe-style frames in Studer mode; some modes report no discharge voltage limit (goodwe, studer) or no SOH (srd), and those fields are omitted, not zero; Victron-style temperatures (0x373) are whole kelvin; several unsupported names may be RS485-only on this BMS.

### RS485 battery

| Level | Protocols |
|---|---|
| verified | pacemodbus |
| captured | pylon, wow, voltronic, luxpower_vo3 |
| unsupported | growatt, se, pylon_f |

### RS485 inverter

| Level | Protocols |
|---|---|
| unverified | srne, solis, deye, huawei, sofar, goodwe, goodwe_mt, solax, must, growatt_sph, growatt_tlx |

### RS485 generator controller

| Level | Protocols |
|---|---|
| unverified | deepsea, datakom |

Register maps received but not implemented (December 2026): Luxpower (the "Guidance to Lux MODBUS protocol" covers framing and wiring only, no register list), "SunSpec" (the map supplied is an NES SOZ-03 irradiance / weather sensor, not a SunSpec inverter), SmartGen HGM400 (register names without units or scaling), ComAp InteliLite (value addresses depend on each controller's configuration and must be exported from InteliConfig), Woodward GC3400XT (a group controller of several gensets; draft document, power scaling not defined).

## RS485: wiring and bench tools

On the LMH tested, **RS485-3 (A3 / B3 / GND3) is `/dev/ttyACM1`**; an FT232 USB adapter showed up as `/dev/ttyUSB4`. Device names can change between boots: for a permanent setup use a stable name from `ls -l /dev/serial/by-path/` as the `port` in the config.

- The on-board ports are isolated: connect **GND** as well as A and B (a missing GND corrupted frames).
- No reply: swap A and B first. A/B labels are not consistent between vendors.
- The on-board ports do not need (and do not support) the Linux RS485 ioctl; direction is handled in hardware.
- The BMS must be set to the matching protocol in PbmsTools for the RS485 port you connect to. The BMS has one RS485 protocol per mode.
- RS485 is polled: a BMS does not broadcast, so `sniff` only sees traffic if something (an inverter) polls it. With only the BMS connected, use `probe`.

### The `-device` flag

Batteries, inverters and generators are never mixed up and the kind is never guessed, neither from the device nor from the protocol name. On the command line it is the required **`-device battery|inverter|generator`** flag of `poll` (`battery|inverter` for `probe -style`); in the config it is the required `class` field. A protocol is looked up only in that device's list, so the same name could exist in several lists without clashing. A wrong pairing is refused with a hint:

```
$ lmh-can poll /dev/ttyUSB4 -device battery -protocol srne
error: "srne" is an inverter protocol, not a battery one: use -device inverter
```

### Commands

```
lmh-can poll  PORT -device battery  -protocol pacemodbus [-baud 9600] [-parity N] [-stop 1] [-slave 1] [-once] [-interval 1] [-stale 10]
lmh-can poll  PORT -device inverter -protocol srne|solis|deye|huawei|sofar|goodwe|goodwe_mt|solax|must|growatt_sph|growatt_tlx [same flags]
lmh-can poll  PORT -device generator -protocol deepsea|datakom [same flags]
lmh-can probe PORT -device battery  -style pylon|voltronic|luxpower [-slave N] [-adr 2,1] [-out file]
lmh-can probe PORT -device inverter -style srne|solis               [-slave N] [-out file]
lmh-can probe PORT -ascii '~20024642E00202FD33\r'        one raw ASCII request
lmh-can probe PORT -hex '01 03 00 00 00 0a c5 cd'        one raw request, hex
lmh-can probe PORT -modbus -slave 1 -start 0 -count 110  dump Modbus holding registers (decimal, hex, signed)
lmh-can sniff PORT -baud 9600 [-seconds 120] [-gap 15] [-out capture.txt]    receive only
```

- `poll -once` reads once and prints indented JSON; without it, one JSON line per `-interval`. `-slave` defaults to the protocol's address.
- `probe` sends read-only requests and prints each reply (TX / RX as hex plus ASCII). The raw modes (`-ascii`, `-hex`, `-modbus`) need no `-device`.
- `-modbus` dumps with decimal addresses: a table's register N is address N-1.

## RS485 battery protocols

### pacemodbus (verified)

PACE BMS Modbus RTU V1.3, function 3, slave 1, 9600 8N1. Registers 0-39 every poll (current, voltage, SOC / SOH, capacities, cycles, up to 16 cell voltages, temperatures, limits, warning / protection / status flags decoded by name) and the version / serial strings once. The Go port reads the same values as the earlier Python reader on the real BMS.

### pylon (captured)

Pylontech RS485 protocol: ASCII frames `~ VER ADR CID1 CID2 LENGTH INFO CHKSUM \r`, VER 20, CID1 46. Written from `probe` replies of this BMS, not from the vendor document. Per poll: 0x42 (analog values: 16 cell voltages, 5 temperatures, current, voltage, remaining and total capacity, cycles) and 0x92 (charge / discharge limits, flags byte); manufacturer (0x51) and serial (0x93) once.

- The BMS answers **address 2 only** (`-slave` is the ADR byte, default 2).
- No SOC field: `soc_pct` is derived as remaining / total capacity, so it is not an integer like the BMS display.
- `temps_c` lists the five sensors in protocol order; which is cell / MOSFET / ambient is not identified, so none is mapped to `temperature_c`.
- Current is signed 0.1 A, positive = charging. The flags byte of 0x92 is reported raw as `request_flags_raw`.
- The serial from 0x93 is cut at 16 characters.
- Alarm info (0x44) and system parameters (0x47) got no reply, so alarms / protections are not available in this mode.

### wow (captured)

Modbus RTU, slave 1, 9600 8N1. A register dump of the BMS in WOW mode shows registers 0-39 are the **same block as the PACE map with the PACE scales** (current 0.01 A, cells in mV, limits 0.1 V / 0.1 A), so the decoder reuses it. Cross-checked against Pylon replies from the same BMS (cells add up to the pack voltage, 279.91 Ah, 50 cycles, 54.4 V charge limit, 0 A charge current limit, 200 A discharge limit).

- The vendor's "WOW Comprehensive Modbus Map" PDF is **wrong for this BMS**: it gives current 0.1 A and cells 0.01 V, and its "limit" registers hold protection thresholds in other units. Do not decode from the PDF.
- Addresses 60-109 look like the protection parameter table; not decoded.
- Flag registers 9 / 10 / 11 are reported raw (`alarm_raw`, `protection_raw`, `status_raw`); their bit meanings in this mode are not confirmed. Version / serial are not read.

### voltronic (captured)

From Voltronic's "Inverter and BMS 485 communication Protocol" (2020), checked on the BMS (voltage, capacities and limits match the Pylon and PACE readings). The frames look like Modbus RTU but the reply carries a 2-byte **word** count where Modbus has a 1-byte byte count, so it has its own client. Slave 1 is the common address.

- Reads `0x10-0x35` (cells, temperatures, current, voltage, SOC, total capacity), `0x36-0x3F` (packs online, alarm / protect words, design capacity), `0x70-0x77` (limits, enable bits, remaining capacity); version once.
- Cell voltages are really 0.1 V here (33 = 3.3 V), so cells read 3300 mV flat and **no min / max / spread is published**. The scale is still checked against the module voltage in case another firmware uses mV.
- Current = charge current minus discharge current. This BMS has 4 temperature sensors (the document says 6) and unused slots read 0xFFFF; they appear as `temps_c`, none mapped to the MOSFET.
- `charge_disabled` in the status flags is the BMS asking the charger to stop (its charge current limit is 0 A).
- Alarm / protect words are decoded with the document's bit names and also published raw; seen at zero only so far.

### luxpower_vo3 (captured)

From "Communication Protocol between Luxpowertek Hybrid inverter and battery, RS485" V0.3. Modbus function 3, 9600 8N1, slave 1, 16 registers from address 0, but **little-endian**: the request is `01 03 00 00 10 00` plus CRC, and each data word in the reply is low byte first. Checked on the BMS: it answers this request and rejects the standard big-endian one with exception 3.

- Registers: charge voltage, max charge / discharge current, SOC (low byte) / SOH (high byte), full capacity, voltage, current, status bits, fault code, warning code, max / min cell mV, max / min cell temperature, parallel number, cycles.
- Full capacity is whole Ah only (279 for 279.91). Cell min / max / spread are real mV here (3351-3358 mV in the capture).
- Fault and warning codes are published raw (the document gives no bit meanings); seen at zero only.

### growatt, se, pylon_f (unsupported)

No document and no capture of a request format.
- **pylon_f**: `probe -device battery -style pylon` got no reply to any of the 14 requests (addresses 2 and 1, 9600 8N1), so it is not plain Pylon at those settings.
- **growatt**: needs the vendor's "SPF BMS RS485 protocol" document, or a `probe -modbus` dump.
- **se**: probably Schneider; needs a dump or document.

## RS485 inverter protocols

Inverters publish the same `<topic>/state` and `<topic>/status` pair as batteries, but with an inverter record: battery side, PV inputs, charging, grid, output, load, temperatures, faults and energy counters. A field the protocol does not report is omitted, not zero.

### srne (unverified)

From "Energy storage inverter MODBUS communication protocol V1.7" (2022-07-04), also used by the HF / HFP series (checked against the HFP4850S80-H manual). Standard Modbus RTU, function 3, 9600 8N1, at most 32 registers per read, register addresses in hex, 32-bit values low word first. **Not run on a real inverter yet.**

What is read:

| Block | Content | When |
|---|---|---|
| `0x100`-`0x111` | battery SOC / voltage / current / temperature, PV 1 and 2, charge state and power | every poll |
| `0x200`-`0x21F` | fault bits and codes, machine state, bus, grid, output, load | every poll |
| `0x220`-`0x225` | heat sink temperatures, PV charge current | every poll, best effort |
| `0xF02D`-`0xF03F`, `0xF046`-`0xF04B` | today's and accumulated energy counters, working hours | every poll, best effort; a block the inverter rejects is not asked again |
| `0x14`-`0x17`, `0x1A`-`0x1D`, `0x35`- | versions, RS485 address, model code, protocol version, serial | once |

- A full cycle takes about one to two seconds (Modbus gap between requests).
- The second PV input is published only after it has reported a non-zero value.
- Fault codes are named from the HFP manual's table (section 6.2); codes not in it appear as numbers. `fault_bits_raw` is the raw 64-bit field.
- Battery current is positive while charging. Temperatures: controller (high byte of `0x103`) and battery (low byte) in whole degrees; a sensor reading 0 is not reported.
- Not decoded: settings (`0xE000` and up), the 7-day history, fault history, phase B / C values. The driver never writes.

**Wiring and settings (HFP series manual, section 5.2):**
- RJ45 RS485 port: **pin 7 = A, pin 8 = B, pin 2 = GND**. Pin 1 is a +5 V supply: do **not** connect it to the LMH.
- RS485-2 is the PC / telecom port; RS485-1 is meant for the WiFi / GPRS module.
- In the inverter's setup menu, set RS485-2 communication to **[32] SLA** (default), not **[32] BMS** (in BMS mode the port expects a battery, not a master).
- The inverter's RS485 address is menu parameter 14 (default 1); pass another one with `-slave`.
- The manual also lists a USB-B port (CH340 USB-serial) for the vendor's PC software. Plugging that into the LMH should appear as a `/dev/ttyUSB*` port; whether it speaks the same register map has **not** been checked. It avoids the RS485 wiring and the [32] setting.

**First test:**

```
lmh-can probe /dev/ttyUSB4 -device inverter -style srne -out srne_probe.txt
lmh-can poll  /dev/ttyUSB4 -device inverter -protocol srne -once
```

If nothing answers: swap A and B; try the address shown by parameter 14 (`-slave`); check the RS485-2 mode is SLA; check GND. Send the probe output if it still fails.

### solis (unverified)

For Solis hybrid inverters (tested against the map for the S6-EH3P5-18K02-NV-YD-L). Written from the supplied "Universal Energy Modbus Map" sheet and the S6-EH3P manual. Modbus RTU, **function 4 (input registers)**, 9600 8N1, slave 1, the documented 33xxx numbers used directly as wire addresses, 32-bit values **high word first**. **Not run on a real inverter yet.**

The sheet has damaged rows (hex addresses that Excel turned into numbers), so each address used was checked against its neighbours; the rows that could not be confirmed are marked below.

| Block | Content | When |
|---|---|---|
| `33049`-`33058` | PV strings 1-4 voltage / current, total DC power | every poll |
| `33071`-`33096` | DC bus, grid-port phases A / B / C voltage and current, active power, inverter temperature, frequency, working state | every poll |
| `33132`-`33156` | battery voltage / current / direction, SOC, SOH, BMS charge / discharge limits, house load, backup load, grid power, backup phases, battery fault words | every poll |
| `33116`-`33121` | five fault words, working-status word | every poll, best effort |
| `33029`-`33036` | PV energy total / today | best effort; a block the inverter rejects is not asked again |
| `33161`-`33180` | battery charge / discharge, grid import / export, load energy (total / today) | best effort, same rule. **Not in the sheet** (its rows there are damaged); the layout is from memory of the Solis protocol, so treat as unconfirmed |
| `33000`-`33003`, `33004`-`33019` | model number, versions, serial | once |

- Battery current is positive while charging (direction register 33135: 0 = charge, 1 = discharge). `battery_power_w` is computed from voltage and current.
- `grid_power_w` is positive while **exporting** (the sheet's note for 33151). `output_power_w` is the AC active power at the grid port, signed as the inverter reports it. Both signs are unconfirmed until read on the inverter.
- The BMS limits are published only when at least one of them is non-zero (both zero means no BMS is talking to the inverter).
- Working state 33095: 0 waiting, 1 open loop, 2 soft start, 3 generating; any other value is shown as "fault or protection (0x....)".
- Fault names come from the sheet's list of fault entries, read as one bit per entry in order across the five words. That reading is an assumption until a fault is seen; unnamed bits appear as "fault word N bit M". `fault_bits_raw` has the raw words. The two battery fault words are shown raw (the sheet gives no bit names).
- Backup voltage is 0.1 V in the protocol but listed as 0.01 V in the sheet; the driver takes whichever gives a mains-like number.
- Strings 1 and 2 are always published; 3 and 4 appear after they have reported something.
- Not decoded: settings and the storage-mode word (33132), the meter registers (33251 and up), history. The driver never writes.

**Wiring and settings (S6-EH3P manual, 3.10):**
- Use the **RS485** RJ45 port ("third-party external devices"), not METER or BMS: **pin 5 = A (blue/white), pin 4 = B (blue)**, EIA/TIA 568B. The manual shows no GND pin, so connect only A and B.
- The manual lists **no setting** for this port: no baud, no address, no mode. Try the defaults first (9600 8N1, address 1). The manual does say third-party access uses the protocol document from Solis, which is what the sheet follows.
- The USB COM port at the bottom is for Solis data loggers only. Do not plug anything else into it.

**First test:**

```
lmh-can probe /dev/ttyACM1 -device inverter -style solis -out solis_probe.txt
lmh-can poll  /dev/ttyACM1 -device inverter -protocol solis -once
```

The probe also sends the same PV block as function 3, for comparison. If nothing answers: swap A and B, check you are on the RS485 port, try `-slave 2..` and `-baud 19200`. Send the probe output if it still fails.

### Inverters from register documents (unverified)

All read-only, from the documents in `Modbus Register map/inverter`. None has run on a real inverter: check the first readings against the inverter's display and correct the decoder from real replies. Where a document does not state a sign or a unit, the driver's comment says what was assumed.

| Protocol | Inverters | Registers | Notes |
|---|---|---|---|
| `deye` | Deye SUN-xK-SG04LP3 (three-phase LV hybrid) | fn 3, 0x01F4.., 0x0204..0x02A7 | From the Solarman / Home Assistant list. Deye's signs (battery + = discharging, grid + = buying) are turned to the model's. Grid currents and load currents are not in the list: only L1 voltage / inverter current are reported, no per-phase entries |
| `huawei` | Huawei SUN2000 | fn 3, 32016.., 32064..32095, 32106..32117; optional 37100.. meter, 37758.. LUNA2000 | Blocks must not cross undefined addresses (Huawei refuses the whole request). Number of strings from 30071. No battery voltage / current in the map: battery by SOC and power |
| `sofar` | Sofar storage, ME3000SP type | fn 3, 0x0200..0x0245 | Fault bits named from the document. Signs of battery and feed-in power and the battery temperature unit are taken from the register names |
| `goodwe`, `goodwe_mt` | GoodWe grid-tie: 0x0200 map (DT / SDT…) and the MT series 0x0300 map | fn 3 | Factory address 247. No battery |
| `solax` | Solax X1 / X3-Hybrid-G4 | fn 4, 0x0000..0x0027 (+ 0x0040.., 0x0088.., 0x00BA..), serial fn 3 | The document lists the X1 (single-phase) grid registers only |
| `must` | Must PH1800 / PV1800 / PH3000 and rebrands | fn 3, 25201..25274 (+ PV charger 15201..) | No SOC register. The document names no function code or line settings |
| `growatt_sph`, `growatt_tlx` | Growatt SPH (and MIX); MIN TL-X / TL-XH, MOD TL3-XH | fn 4, 0..124 + 1000..1124; 3000..3124 (+ battery 3125..) | Growatt Protocol II V1.39. The off-grid SPF series uses another protocol |

### Generator controllers (unverified)

From the documents in `Modbus Register map/generator`. The controller, not the engine brand, decides the protocol.

| Protocol | Controllers | Registers | Notes |
|---|---|---|---|
| `deepsea` | DeepSea (DSE) GenComm | fn 3, 1024..1103 (+ alarms 2048..) | Engine, generator, mains. No state or run hours in the page supplied. Values outside the documented range are not reported (sensor missing / failed) |
| `datakom` | Datakom D-500 / D-700 | fn 3, 10240..10341 (+ engine, alarms, status, counters) | Power read as kW x10 (unit not in the shortlist); power factor listed as x10, not reported outside -1..1 |

Neither document gives the word order of 32-bit values: the drivers learn it from the first voltage read (a mains voltage in 0.1 V fits in 16 bits, so its high word is zero).

```
lmh-can poll /dev/ttyACM1 -device generator -protocol datakom -slave 1 -once
```

## Capturing an unsupported protocol

For a protocol with no document: set it on the BMS in PbmsTools, connect the LMH **in parallel** with the inverter on the RS485 lines (A to A, B to B, GND), keep the stub short, and record while the inverter is polling:

```
lmh-can sniff /dev/ttyACM1 -baud 9600 -seconds 120 -out capture.txt
```

Each line is one burst of bytes (normally a request or a reply) with time, length, hex and ASCII. `-gap` (ms of silence that ends a burst, default 15) can be lowered if request and reply merge or raised if a frame splits. The sniffer never transmits. One capture per protocol, with the inverter connected and running, is enough to write and test a decoder. If the line is not 9600 8N1, say what the manual states (`-baud`, `-parity`, `-stop`).

Without an inverter, `probe` can only ask questions the tool already knows how to phrase (the styles above, or a raw request). A BMS that only answers its own inverter's exact query needs the inverter capture.

### Adding a CAN protocol

1. On the BMS, select the protocol in PbmsTools.
2. Capture a few minutes: `candump -L can1 > capture.log`.
3. `lmh-can replay -protocol pylontech -file capture.log`: IDs shown as `NOT decoded` need a decoder.
4. Get the vendor's frame specification, implement the decoder in `internal/protocol/`, add the capture to the tests with expected values, register it, and mark it `Unverified` until the values match the BMS display.

## CAN

`run` and `listen` never change interface settings: they check that the interface is up and that the kernel bitrate matches the config, and refuse to start otherwise. The agent in managed mode does set up the interfaces it is given (see [LMH agent](#lmh-agent)).

```
sudo ip link set can1 down
sudo ip link set can1 type can bitrate 500000 listen-only on
sudo ip link set can1 up
```

On this unit the back-panel CAN0 terminals appear as `can1`; confirm with `ip -br link | grep -i can`. `examples/lmh-can-iface@.service` applies the settings at boot. If a BMS stays silent in listen-only mode, try `listen-only off`. `lmh-can listen can1 -protocol pylontech` is the quick CAN bench check. CAN is battery only.

## First-time setup and running

### Build

```
go test ./...
go build -o lmh-can ./cmd/lmh-can                                                          # native
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "-s -w" -o lmh-can ./cmd/lmh-can   # for the LMH
```

### Wizard

```
./lmh-can setup
```

It asks what you are connecting (**BMS / inverter** / generator), then:

- **BMS:** the link (CAN or RS485).
  - *CAN:* protocol, bitrate, interface (it lists those it finds), device name, listen-only, optional MQTT, config path. It shows the `ip link` commands and runs them with `sudo` if you agree.
  - *RS485:* protocol, serial port (it lists `/dev/ttyACM*` and `/dev/ttyUSB*`), baud, data format (8N1 / 8E1 / 8O1 / 8N2), device address, name, optional MQTT, config path.
- **Inverter:** RS485 only, same questions as RS485 above, with the inverter protocol list.
- **Generator:** not implemented; it says so and exits.

It writes the config (with the right `class`) and offers to show live data (`listen` for CAN, `poll -device ...` for RS485).

### Run

```
lmh-can run -config /etc/lmh-can/config.json         # publish to MQTT
lmh-can run -config examples/config.json -stdout     # print instead of publishing
lmh-can protocols                                    # list protocols and their levels
lmh-can version
```

`examples/lmh-can.service` runs it under systemd (with `SupplementaryGroups=dialout` for the serial ports).

## Config

Examples: `examples/config.json` (CAN), `examples/config-rs485.json` (RS485 battery), `examples/config-inverter.json` (RS485 inverter).

| Key | Meaning |
|---|---|
| `mqtt.host`, `port`, `client_id`, `username`, `password` | Broker (port defaults to 1883) |
| `mqtt.topic_prefix` | Default `lmh` |
| `buses[].interface` | CAN interface name, e.g. `can1` |
| `buses[].bitrate` | Must match the kernel setting |
| `rs485[].port` | Serial port, e.g. `/dev/ttyACM1` or a `/dev/serial/by-path/...` name |
| `rs485[].baud`, `parity`, `stop_bits` | Default: the protocol's baud (9600), `N`, `1` |
| `rs485[].slave` | Device address 1-247, default: the protocol's (1; 2 for pylon) |
| `device.name` | Letters, digits, `-`, `_`; used in the topic |
| `device.class` | **Required**: `battery` (CAN or RS485) or `inverter` (RS485 only). No default |
| `device.protocol` | From the list of that class |
| `device.topic` | Optional override of `<prefix>/<name>` |
| `device.interval_s` | Poll / publish period, default 1 |
| `device.stale_after_s` | No good reading for this long = stale, default 10 |

One device per CAN interface and per RS485 port is enforced (CAN protocols use fixed frame IDs with no sender address, so two devices on one bus would overwrite each other). Device names must be unique across both link types. A config without `class` is rejected with a message saying so.

## MQTT

| Topic | Payload | Retained |
|---|---|---|
| `<prefix>/<name>/state` | JSON state, once the core values have arrived (battery: voltage, current, SOC; inverter: battery voltage and machine state) | yes |
| `<prefix>/<name>/status` | `waiting`, `online` or `stale` | yes |
| `<prefix>/lmh-can/status` | `online` / `offline` (broker last-will) | yes |

Common rules:
- Fields a protocol does not report are omitted, not zero.
- `stale: true` means no good reading for `stale_after_s`; the values are the last ones seen (consumers must check `stale`). `bus_errors` counts kernel error frames (CAN) or failed polls (RS485) since start.
- Messages are QoS 0. The device status is re-published every 10 s and the service status on every reconnect.

### Battery state

```json
{"device":"bms1","protocol":"pylontech","ts":1793290951,"stale":false,"bus_errors":0,
 "voltage_v":55.95,"current_a":-0.7,"power_w":-39.2,"soc_pct":99,"soh_pct":100,"temperature_c":33.2,
 "charge_voltage_limit_v":54.4,"charge_current_limit_a":0,"discharge_current_limit_a":200,"discharge_voltage_limit_v":47,
 "modules":1,"protection_raw":"0200","alarm_raw":"0000","request_flags_raw":"0000","id":"pN"}
```

- `current_a` is positive while charging; `power_w` is computed.
- `protection_raw`, `alarm_raw`, `request_flags_raw` are hex as received. Bit meanings are decoded to names only where a protocol documents them (`flags.warnings` / `protections` / `status`, present with empty lists when nothing is set; so far PACE Modbus and Voltronic; Luxpower reports status flags only). `flags` entries with `null` lists mean "not decoded", not "none".
- RS485 batteries can add `cell_temps_c`, `temps_c` (sensors in protocol order, role unknown), `mosfet_temp_c`, `ambient_temp_c`, `cell_temp_min_c` / `cell_temp_max_c`, `status_raw`, `balance_mask_raw`, `version`, `model_serial`, `serial`, `manufacturer`. `temperature_c` is set only where one pack temperature is defined. Unused cell slots are left out of `cells_mv`.

### Inverter state

Example with synthetic values (`class` is always `"inverter"`):

```json
{"device":"inv1","class":"inverter","protocol":"srne","ts":1793972198,"stale":false,"bus_errors":0,
 "state":"mains powered operation","state_code":4,
 "battery_soc_pct":90,"battery_voltage_v":51.2,"battery_current_a":67,"battery_power_w":3430.4,"battery_temp_c":25,
 "charge_state":"constant voltage","charge_power_w":5000,"pv_charge_current_a":12.3,"mains_charge_current_a":0,
 "pv":[{"voltage_v":350,"current_a":12,"power_w":4200}],"pv_power_w":4200,
 "grid_voltage_v":230.1,"grid_current_a":5.5,"grid_frequency_hz":50.01,
 "output_voltage_v":230,"output_current_a":6.2,"output_frequency_hz":50,"bus_voltage_v":390,
 "load_current_a":7,"load_power_w":1500,"load_apparent_va":1600,"load_pf":0,"load_pct":30,
 "temps_c":{"controller":41,"heatsink_dcac":48,"heatsink_dcdc":45.2},
 "fault_codes":[14],"faults":["inverter overload"],"fault_bits_raw":"0000000000000000",
 "today":{"pv_energy_kwh":15.6,"battery_charge_ah":40},"totals":{"pv_energy_kwh":1200.5},
 "version":"software 1.05 / 1.06, hardware 2.00 / 2.01","model_code":7,"rs485_address":1,"running_days":200}
```

- `battery_current_a` is positive while charging. `battery_power_w` and `pv_power_w` (sum of the inputs) are computed.
- `today` and `totals` hold the energy counters the inverter keeps; only counters the inverter reported appear.
- A protocol whose inverter reports a total PV power (Huawei, Sofar, Growatt) publishes that total as `pv_power_w` instead of the sum of the inputs.
- `faults` are names for the codes the protocol documents; unknown codes appear as `fault <n>`.

### Generator state

Example with synthetic values (`class` is always `"generator"`):

```json
{"device":"gen1","class":"generator","protocol":"datakom","ts":1796000000,"stale":false,"bus_errors":0,
 "state":"master genset on load","state_code":13,"mode":"auto",
 "voltage_v":229.8,"frequency_hz":49.98,"current_a":150.4,"power_w":105400,"reactive_power_var":31200,
 "apparent_power_va":110000,"power_factor":0.9,
 "phases":[{"voltage_v":229.8,"current_a":150.4},{"voltage_v":230.1,"current_a":149},{"voltage_v":230,"current_a":151}],
 "line_voltages_v":[398.2,398.5,398],
 "mains_voltage_v":230.5,"mains_frequency_hz":50,"mains_power_w":0,
 "engine_rpm":1502,"oil_pressure_kpa":420,"coolant_temp_c":81.5,"oil_temp_c":90.2,"fuel_level_pct":65.5,"battery_voltage_v":26.12,
 "totals":{"energy_kwh":5432.1,"run_hours":1234.56,"starts":321},
 "alarms_raw":"0004…","version":"hw 2, sw 58"}
```

- `voltage_v` and `current_a` are phase L1 (the only phase of a single-phase set); `phases` lists every phase in use. `power_w` is the total active power.
- `totals` are the controller's counters; the backend derives "today" from them.
- `alarms_raw` is the alarm words in hex; their bit / code meanings are not in the documents supplied.

## LMH agent

`lmh-can agent` puts the LMH itself on MQTT, identified by its CPU serial (`Serial` in `/proc/cpuinfo`; `-id` / `LMH_ID` overrides it, there is no other fallback):

| Topic | Direction | Payload |
|---|---|---|
| `lmh/<cpu_id>/status` | up, retained | `{"v":1,"state":"online","id":...,"ts":...,"version":...,"hostname":...,"uptime_s":...}`, re-published every `LMH_HEARTBEAT_S` (30 s). Last will: `{"v":1,"state":"offline","id":...}` |
| `lmh/<cpu_id>/cmd` | down (subscribed) | `ping`, or `{"cmd":"ping","request_id":"..."}` |
| `lmh/<cpu_id>/cmd/resp` | up | `{"v":1,"cmd":"ping","ok":true,"request_id":...,"ts":...}`; unknown commands get `"ok":false` |
| `lmh/<cpu_id>/config` | down (subscribed, retained) | the devices to run, from the backend: `{"v":1,"version":N,"devices":[{"id","type","name","link","protocol","port","baud","slave","parity","stop_bits"}]}` |
| `lmh/<cpu_id>/config/ack` | up | `{"v":1,"version":N,"ok":true,"devices":[{"id","status":"started"\|"error","error"}]}` |
| `lmh/<cpu_id>/dev/<id>/state` | up, not retained | each running device's state (the battery / inverter JSON below) |

"online" is published only after the broker has acknowledged the subscriptions.

**Managed mode** (`internal/managed`): every new config `version` makes the running drivers match the list. Removed or changed devices are stopped; new ones are started with the same drivers as `poll` / `run`, the battery, inverter or generator list chosen by the device's `type` (never inferred). `port` is a label mapped by `LMH_PORTS` (e.g. `RS485-3=/dev/ttyACM1`), a serial path used as is (`/dev/ttyUSB<n>`, `/dev/ttyACM<n>`, `/dev/serial/by-id/...`), or a CAN interface by name (`can0`, `can1`). For a CAN device the agent first sets the interface to the device's bit rate, listen-only per `LMH_CAN_LISTEN_ONLY` (default `on`), `restart-ms 100`, and brings it up (`ip link set …`; the unit grants only `CAP_NET_ADMIN` for this); nothing is changed when the interface already has those settings. Listen-only `on` never acknowledges frames, so a BMS alone on its bus with the LMH (no inverter) stays silent: set `LMH_CAN_LISTEN_ONLY=off` there. The CAN driver still never transmits. A device that cannot start is reported in the ack with the reason (no driver for that type, unknown protocol, port not set up, cannot open the port, CAN interface down or at another bit rate, port already used: one device per port for now). The same device list again with a version not newer (the retained config after a reconnect) is ignored; a different list is always applied, even with a lower version. Readings are published unretained, without the `status` topic. On a clean stop the agent publishes "offline" itself; on a crash or a lost link the broker publishes the last will.

Settings come from flags or the environment: `LMH_MQTT_HOST`, `LMH_MQTT_PORT` (1883), `LMH_MQTT_USER`, `LMH_MQTT_PASS` (environment only), `LMH_TOPIC_PREFIX` (`lmh`), `LMH_HEARTBEAT_S` (30), `LMH_PORTS`, `LMH_CAN_LISTEN_ONLY` (`on`). No TLS yet. The service runs as user `lmh-can` with groups `dialout` and `plugdev` (on the test LMH the FTDI adapter is `root:plugdev`) and the capability `CAP_NET_ADMIN` (CAN interface setup only).

Install as a service (`lmh-agent.service`, user `lmh-can`, settings in `/etc/lmh-can/agent.env`):

```
sudo LMH_MQTT_HOST=100.95.9.96 LMH_MQTT_USER=lmh LMH_MQTT_PASS=... examples/install-agent.sh
```

Run it again without `LMH_MQTT_HOST` to update the binary and keep the settings. Installed and run on the LMH (CM5, id `d9400cf23b58ae43`) against the local Mosquitto: online, ping, clean stop and kill -9 (last will) all seen by the backend. Managed mode (0.9.5, 0.9.6): the LYTUP S15000 BMS on the FTDI adapter (`/dev/ttyUSB4`, pacemodbus, slave 1) was connected from the backend's UI and its readings reached the dashboard. Only RS485-3 and CAN-1 are mapped so far; RS485-1 / RS485-2 need their `/dev/ttyACM*` confirmed.

## Layout

```
cmd/lmh-can           command line (setup, listen, poll, sniff, probe, run, replay, protocols)
internal/wizard       interactive setup (battery and inverter)
internal/canbus       SocketCAN, fake bus, candump parser, interface check
internal/serialport   termios serial port (stdlib), in-memory fake
internal/modbus       Modbus RTU master (read holding and input registers)
internal/rs485        RS485 protocol registries (batteries, inverters, generators), pollers, Pylon ASCII
                      framing, Voltronic and Luxpower clients, inverter drivers (SRNE, Solis, Deye,
                      Huawei, Sofar, GoodWe, Solax, Must, Growatt), generator-controller drivers
                      (DeepSea, Datakom), sniffer, probe requests
internal/protocol     CAN decoders and the CAN protocol registry
internal/model        normalized Battery, Inverter and Generator state
internal/engine       per-device loop (CAN frames or polled Source): decode, stale detection, publish
internal/publish      MQTT client, stdout and in-memory publishers
internal/config       JSON config loading and validation
examples/             configs, systemd units, a real Pylontech capture
```

## Limitations

- **Device kinds:** battery (CAN, RS485), inverter and generator (RS485 only). Inverters and generators over CAN are not implemented.
- **Inverter / generator:** 11 inverter and 2 generator-controller protocols, all from documents; none has run on a real device. Telemetry only, no settings, never a start / stop command.
- **CAN:** classic CAN only (no CAN FD); 11-bit frame IDs for the current decoders; no transmit path in use, so polled CAN protocols (PACE's own CAN protocol) are not supported yet (`Bus.Send` exists for them).
- **RS485:** read requests only, one device per port, no register writes. Modbus-style protocols differ in framing (Voltronic: word-count length; Luxpower: little-endian), so each has its own small client. Pylon-style protocols are ASCII frames with their own poller. Three battery protocols (growatt, se, pylon_f) are unsupported.
- **MQTT:** the built-in client is QoS 0 only (publish, and subscribe for the agent), no TLS. Use a local broker, or swap in a full client behind the `Publisher` interface if TLS is needed.
- **Stale values are kept, not cleared.**
- **Bit meanings** for alarm / protection / status words are decoded only where a document or a capture confirmed them; otherwise they are raw hex.
