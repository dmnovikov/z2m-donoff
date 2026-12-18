package bridge

// A device that is a thermostat itself (a Tuya wall thermostat): it switches its heater by its own sensor.
// The donoff thermostat commands stay the same (hotter=1/2, ctempl/dtempl/ntempl/atempl, tmatrix, tdelta,
// termostat=0), but instead of switching relay 1 the bridge writes to the device its mode (heat), the level
// of the hour as its setpoint, tdelta as its dead zone and the manual preset (its own schedule off).
// hotter=0 leaves the device alone (it works as set on its panel); termostat=0 / hotter=0 send mode off.

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DevThermo: the zigbee2mqtt properties of the thermostat of the device.
type DevThermo struct {
	Mode string `json:"mode"` // system_mode
	On   string `json:"on"`   // heat
	// Cool: the mode for cooling (cool): cooler=1 sends it with the level of the hour (as the cooler of
	// donoff2, the day/night level); "" = the device only heats, cooler=1 is refused
	Cool         string  `json:"cool,omitempty"`
	Off          string  `json:"off"`                     // off
	Setpoint     string  `json:"setpoint"`                // current_heating_setpoint
	Min          float64 `json:"min"`                     // the setpoint range of the device, C
	Max          float64 `json:"max"`                     //
	Step         float64 `json:"step,omitempty"`          // 0.5: the level is rounded to it
	Deadzone     string  `json:"deadzone,omitempty"`      // deadzone_temperature: tdelta goes there, "" = not sent
	DeadzoneMin  float64 `json:"deadzone_min,omitempty"`  //
	DeadzoneMax  float64 `json:"deadzone_max,omitempty"`  //
	DeadzoneStep float64 `json:"deadzone_step,omitempty"` // tdelta is rounded to it, 0.1 if omitted (X5H: 0.5)
	Preset       string  `json:"preset,omitempty"`        // preset: set to Manual while hotter is on, "" = not sent
	Manual       string  `json:"manual,omitempty"`        // manual
	// Sensor: the property choosing the sensor the device follows (sensor); Sensors: tsensor name -> its
	// value, {"temp_out": "internal", "temp_ext": "external", "both": "both"}. tsensor is always the one the device
	// follows (devFollowSensor); while hotter is on the bridge holds the chosen one.
	Sensor  string            `json:"sensor,omitempty"`
	Sensors map[string]string `json:"sensors,omitempty"`
	// Temps: which sensor of the device holds the temperature in each mode of Sensor, {"internal": "temp_out",
	// "both": "temp_out", "external": "temp_ext"}: the device reports one temperature, of the sensor it
	// follows; the other names show -127. Mode not known yet: tsensor, else the first of them in sensors.
	Temps map[string]string `json:"temps,omitempty"`
}

func (t *DevThermo) check() error {
	if t.Mode == "" || t.On == "" || t.Off == "" || t.Setpoint == "" {
		return errors.New("thermostat: mode, on, off and setpoint are required")
	}
	if !(t.Min < t.Max) || t.Step < 0 {
		return errors.New("thermostat: needs min < max, step >= 0")
	}
	if t.Deadzone != "" && !(t.DeadzoneMin > 0 && t.DeadzoneMin < t.DeadzoneMax) {
		return errors.New("thermostat: deadzone needs 0 < deadzone_min < deadzone_max")
	}
	if t.DeadzoneStep == 0 {
		t.DeadzoneStep = 0.1
	}
	if t.DeadzoneStep < 0 {
		return errors.New("thermostat: deadzone_step must be positive")
	}
	if (t.Preset == "") != (t.Manual == "") {
		return errors.New("thermostat: preset and manual go together")
	}
	if (t.Sensor == "") != (len(t.Sensors) == 0) {
		return errors.New("thermostat: sensor and sensors go together")
	}
	if len(t.Temps) > 0 && t.Sensor == "" {
		return errors.New("thermostat: temps needs sensor")
	}
	for k, v := range t.Sensors {
		if !nameRe.MatchString(k) || len(k) >= 16 || k == "temp_remote" || v == "" {
			return fmt.Errorf("thermostat: bad tsensor name %q", k)
		}
	}
	return nil
}

// DevResend: a value the device did not take is sent again after this.
const DevResend = time.Minute

// devProp: what the device told of one property, and what the bridge sent it last.
type devProp struct {
	known  bool
	val    any // float64 or string
	sent   any // nil = nothing sent
	sentAt time.Time
}

type devThermoState struct {
	mode, setpoint, deadzone, preset, sensor devProp
	hotterWas                                int32  // hotter before the button of the device turned it off
	last                                     string // the last out/log line of a change sent: one line per change
}

func devSame(a, b any) bool {
	fa, oka := a.(float64)
	fb, okb := b.(float64)
	if oka && okb {
		return math.Abs(fa-fb) < 1e-6
	}
	return !oka && !okb && fmt.Sprint(a) == fmt.Sprint(b)
}

func devRead(p *devProp, prop string, m map[string]any) bool {
	if prop == "" {
		return false
	}
	switch v := m[prop].(type) {
	case float64, string:
		p.known, p.val = true, v
	case bool:
		p.known, p.val = true, strconv.FormatBool(v)
	default:
		return false
	}
	return true
}

// feedDevThermo takes the thermostat properties of a message; how many were there, and out/log of a
// change made on the device itself. Caller holds mu.
func (s *State) feedDevThermo(m map[string]any, now time.Time) (int, []Msg) {
	t := s.dev.Thermostat
	if t == nil {
		return 0, nil
	}
	pm, ps, pd := s.dt.mode, s.dt.setpoint, s.dt.deadzone
	n := 0
	for _, x := range []struct {
		p    *devProp
		prop string
	}{{&s.dt.mode, t.Mode}, {&s.dt.setpoint, t.Setpoint}, {&s.dt.deadzone, t.Deadzone}, {&s.dt.preset, t.Preset}, {&s.dt.sensor, t.Sensor}} {
		if devRead(x.p, x.prop, m) {
			n++
		}
	}
	s.devFollowSensor(now)
	return n, s.devManual(pm, ps, pd, now)
}

// devManual: while hotter is on, a value set on the device itself becomes the donoff setting, saved:
// the setpoint all the levels (atempl; with hotter=2 the whole tmatrix too), the dead zone tdelta, mode
// off hotter=0. A change on the device: it had the value the bridge wants and tells another one (a late
// report, before it took what the bridge sent, does not count). Caller holds mu.
func (s *State) devManual(pm, ps, pd devProp, now time.Time) []Msg {
	t := s.dev.Thermostat
	if s.sched.Lschm[0] > 0 {
		return nil
	}
	synced, h := s.Synced(), s.hour(now)
	moved := func(prev, cur devProp, want any) bool {
		return prev.known && cur.known && devSame(prev.val, want) && !devSame(cur.val, want)
	}
	var l []string
	on := s.sched.Hotter == 1 || s.sched.Hotter == 2
	switch {
	case !on && s.sched.Hotter == 0 && moved(pm, s.dt.mode, t.Off) && fmt.Sprint(s.dt.mode.val) == t.On:
		// on by the button of the device: the bridge leads it again, as before it was turned off
		s.sched.Hotter = cmp.Or(s.dt.hotterWas, 1)
		l = append(l, "hotter="+itoa(s.sched.Hotter))
	case !on:
	case moved(pm, s.dt.mode, t.On) && fmt.Sprint(s.dt.mode.val) == t.Off:
		s.dt.hotterWas, s.sched.Hotter = s.sched.Hotter, 0
		l = append(l, "hotter=0")
	default:
		if f, ok := s.dt.setpoint.val.(float64); ok && moved(ps, s.dt.setpoint, s.devLevel(synced, h)) {
			v := levelOf(f)
			s.sched.Ctempl, s.sched.Dtempl, s.sched.Ntempl = v, v, v
			if s.sched.Hotter == 2 {
				for i := range s.sched.Tmatrix {
					s.sched.Tmatrix[i] = v
				}
			}
			l = append(l, "atempl="+fnum(f))
		}
		if f, ok := s.dt.deadzone.val.(float64); ok && t.Deadzone != "" && moved(pd, s.dt.deadzone, s.devDeadzone()) {
			s.sched.Tdelta = deltaOf(f)
			l = append(l, "tdelta="+itoa(s.sched.Tdelta))
		}
	}
	if len(l) == 0 {
		return nil
	}
	if err := s.save(); err != nil {
		log.Printf("%s save: %v", s.Prefix(), err)
	}
	s.dt.last = ""
	return []Msg{{Sub: "out/log", Payload: "L:thermostat set on the device: " + strings.Join(l, ", ")}}
}

// levelOf: a setpoint in C as a level setting: whole degrees as they are (21), else hundredths (2050).
func levelOf(f float64) int32 {
	if f == math.Trunc(f) && f > -100 && f < 100 {
		return int32(f)
	}
	return int32(math.Round(f * 100))
}

// deltaOf: a dead zone in C as tdelta: tenths below 5 C (1 C = 10), else hundredths (toDelta100).
func deltaOf(f float64) int32 {
	if t := math.Round(f * 10); t < 50 && math.Abs(f*10-t) < 1e-6 {
		return int32(t)
	}
	return int32(math.Round(f * 100))
}

// devFollowSensor: tsensor is always the sensor the device follows. Not chosen yet, or hotter off (the
// bridge does not hold it), it becomes the choice the device reports, unless the bridge has just sent
// another one the device has not taken yet. Caller holds mu.
func (s *State) devFollowSensor(now time.Time) {
	t := s.dev.Thermostat
	p := &s.dt.sensor
	if t.Sensor == "" || !p.known {
		return
	}
	holding := s.sched.Hotter == 1 || s.sched.Hotter == 2 || (s.sched.Cooler != 0 && t.Cool != "")
	if s.sched.Tsensor != "" && holding {
		return
	}
	if p.sent != nil && !devSame(p.sent, p.val) && now.Sub(p.sentAt) < DevResend {
		return
	}
	for _, name := range s.devTsensors() {
		if t.Sensors[name] == fmt.Sprint(p.val) {
			s.sched.Tsensor = name
			return
		}
	}
}

func roundTo(v, step float64) float64 {
	if step > 0 {
		v = math.Round(v/step) * step
	}
	return math.Round(v*1000) / 1000
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// devWant: put prop=want into set unless the device has it, or it was sent a moment ago. Caller holds mu.
func devWant(p *devProp, prop string, want any, set map[string]any, now time.Time) {
	if prop == "" || p.known && devSame(p.val, want) {
		return
	}
	if p.sent != nil && devSame(p.sent, want) && now.Sub(p.sentAt) < DevResend {
		return
	}
	p.sent, p.sentAt = want, now
	set[prop] = want
}

// devLevel: the setpoint for the device now (C), as the level of hotter. Caller holds mu.
func (s *State) devLevel(synced bool, h int) float64 {
	t := s.dev.Thermostat
	return clamp(roundTo(float64(toLevel100(s.hotLevel(synced, h)))/100, t.Step), t.Min, t.Max)
}

func (s *State) devDeadzone() float64 {
	t := s.dev.Thermostat
	return clamp(roundTo(float64(toDelta100(s.sched.Tdelta))/100, t.DeadzoneStep), t.DeadzoneMin, t.DeadzoneMax)
}

// devThermoTick: while hotter is on, the device must be heating at the level of the hour; while cooler is
// on (a device with Cool), cooling at the day/night level. Caller holds mu.
func (s *State) devThermoTick(now time.Time, synced bool, h int) []Reply {
	t := s.dev.Thermostat
	if t == nil {
		return nil
	}
	hot := s.sched.Hotter == 1 || s.sched.Hotter == 2
	cool := !hot && s.sched.Cooler != 0 && t.Cool != ""
	if !hot && !cool {
		return nil
	}
	name, mode := "hotter", t.On
	if cool {
		name, mode = "cooler", t.Cool
	}
	if s.sched.Lschm[0] > 0 { // as the relay thermostat: a schedule ends it
		s.sched.Hotter, s.sched.Cooler = 0, 0
		return []Reply{{Info: "E:ignore " + name + ", lschm,aofs", Relay: -1}}
	}
	level := s.devLevel(synced, h)
	if cool {
		level = clamp(roundTo(float64(toLevel100(s.dayNight(synced, h)))/100, t.Step), t.Min, t.Max)
	}
	set := map[string]any{}
	devWant(&s.dt.mode, t.Mode, mode, set, now)
	devWant(&s.dt.preset, t.Preset, t.Manual, set, now)
	devWant(&s.dt.setpoint, t.Setpoint, level, set, now)
	if t.Deadzone != "" {
		devWant(&s.dt.deadzone, t.Deadzone, s.devDeadzone(), set, now)
	}
	if v, ok := t.Sensors[s.sched.Tsensor]; ok {
		devWant(&s.dt.sensor, t.Sensor, v, set, now)
	}
	if len(set) == 0 {
		return nil
	}
	r := Reply{Set: set, Relay: -1}
	if l := fmt.Sprintf("L:thermostat %s %sC, %s", mode, fnum(level), name); l != s.dt.last {
		s.dt.last, r.Log = l, l
	}
	return []Reply{r}
}

// devOff: termostat=0 / hotter=0: the device mode off, once. Caller holds mu.
func (s *State) devOff(r *Reply, now time.Time) {
	t := s.dev.Thermostat
	s.dt.mode.sent, s.dt.mode.sentAt, s.dt.last = t.Off, now, ""
	r.Set = map[string]any{t.Mode: t.Off}
	r.Log = "L:thermostat " + t.Off + ", from publisher"
}

// devThermoShow: sh tdevice -> what the device told: mode, setpoint, deadzone, preset. Caller holds mu.
func (s *State) devThermoShow(now time.Time) string {
	if s.dev.Thermostat == nil {
		return "tdevice=none"
	}
	if s.lost(now) {
		return "tdevice=UNKNOWN"
	}
	v := func(p devProp) string {
		if !p.known {
			return "?"
		}
		if f, ok := p.val.(float64); ok {
			return fnum(f)
		}
		return fmt.Sprint(p.val)
	}
	l := []string{"mode=" + v(s.dt.mode), "set=" + v(s.dt.setpoint)}
	if s.dev.Thermostat.Deadzone != "" {
		l = append(l, "dz="+v(s.dt.deadzone))
	}
	if s.dev.Thermostat.Preset != "" {
		l = append(l, "preset="+v(s.dt.preset))
	}
	if s.dev.Thermostat.Sensor != "" {
		l = append(l, "sensor="+v(s.dt.sensor))
	}
	return "tdevice=" + strings.Join(l, ",")
}

func fnum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// devTsensor: tsensor=<name> of a thermostat device: the sensor it follows, sent at once. Caller holds mu.
func (s *State) devTsensor(val string, now time.Time) (r Reply, set bool) {
	t := s.dev.Thermostat
	r.Relay = -1
	if t.Sensor == "" {
		r.Info = "E:the thermostat of the device follows its own sensor"
		return r, false
	}
	v, ok := t.Sensors[val]
	if !ok {
		r.Info = "E:no such sensor, tsensors=" + strings.Join(s.devTsensors(), ",")
		return r, false
	}
	temps := s.devTempsOn()
	s.sched.Tsensor = val
	s.dt.sensor.sent, s.dt.sensor.sentAt = v, now
	r.Info, r.Set = "N:tsensor="+val, map[string]any{t.Sensor: v}
	r.Meta = s.devTempsOn() != temps // the device has not told its mode yet: tsensor names the temperature
	return r, true
}

func (s *State) devTsensors() []string {
	var n []string
	for k := range s.dev.Thermostat.Sensors {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// devTsensorShow: sh tsensor / sh tsensors of a thermostat device, "" = not one of them. Caller holds mu.
func (s *State) devTsensorShow(what string) string {
	switch what {
	case "tsensor":
		if s.sched.Tsensor == "" { // the device has not told yet
			return "tsensor=?"
		}
		return "tsensor=" + s.sched.Tsensor
	case "tsensors":
		return "tsensors=" + strings.Join(s.devTsensors(), ",")
	}
	return ""
}

// devTempsOn: which sensors hold a value now, as a string to compare. Caller holds mu.
func (s *State) devTempsOn() string {
	var b strings.Builder
	for _, sn := range s.dev.Sensors {
		if s.devTempOn(sn.Name) {
			b.WriteString(sn.Name + ",")
		}
	}
	return b.String()
}

// devTempOn: the sensor holds a value now; false for a temperature of Temps that is not of the sensor mode
// of the device. Caller holds mu.
func (s *State) devTempOn(name string) bool {
	t := s.dev.Thermostat
	if t == nil || len(t.Temps) == 0 {
		return true
	}
	gated := false
	for _, n := range t.Temps {
		if n == name {
			gated = true
		}
	}
	if !gated {
		return true
	}
	mode := ""
	if s.dt.sensor.known {
		mode = fmt.Sprint(s.dt.sensor.val)
	} else if v, ok := t.Sensors[s.sched.Tsensor]; ok {
		mode = v
	}
	if n, ok := t.Temps[mode]; ok {
		return n == name
	}
	for _, sn := range s.dev.Sensors { // not known: the first of them
		for _, n := range t.Temps {
			if sn.Name == n {
				return sn.Name == name
			}
		}
	}
	return true
}
