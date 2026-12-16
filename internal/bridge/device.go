package bridge

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FloodGap: a command (not a question) sooner than this after the previous one is dropped, as in donoff2.
const FloodGap = time.Second

// Msg is one topic and payload to publish under the device prefix (after /<user>/<dev_id>/).
type Msg struct {
	Sub      string
	Payload  string
	Retained bool
}

// State is the last values of one device. Safe for concurrent use.
type State struct {
	dev     *Device
	fw      string
	started time.Time
	// Synced says the clock is right (NTP); ClockSynced unless a test sets it. Without it, as in donoff2:
	// sh time answers S=0, and the readings with a timestamp (_json, the group JSON) are not published.
	Synced func() bool

	mu     sync.Mutex
	raw    []int64 // donoff raw values, by sensor
	have   []bool
	relays []relayState
	dt     devThermoState // the thermostat of the device (devthermo.go)
	sched  Schedule       // clock rules of the relays (schedule.go)
	store  string         // where sched is saved, "" = nowhere
	remote remoteState    // temp_remote (thermo.go)

	availOffline bool      // zigbee2mqtt says the device is offline (avail.go)
	z2mDown      bool      // zigbee2mqtt itself is offline (bridge/state) or its broker is lost
	statusSent   string    // the last out/status published
	last         time.Time // the last zigbee2mqtt message
	lastCmd      time.Time
	cmded        bool
}

// NewState for one device; fw goes to out/meta.
func NewState(d *Device, fw string, now time.Time) *State {
	d = d.copy() // its own: "template=" changes the sensors of this device only
	s := &State{dev: d, fw: fw, started: now, Synced: ClockSynced, raw: make([]int64, len(d.Sensors)), have: make([]bool, len(d.Sensors)),
		relays: make([]relayState, len(d.Relays)), sched: defaultSchedule()}
	for i := range s.relays {
		s.relays[i].lastHour = noHour
	}
	return s
}

// Prefix of the device topics: /<user>/<dev_id>/
func (s *State) Prefix() string { return "/" + s.dev.User + "/" + s.dev.DevID + "/" }

// Feed takes one zigbee2mqtt message of the device. Fields that are missing or not numbers keep the old value.
// It returns how many sensors and relays were read, and the out/relays messages of the relays that changed.
func (s *State) Feed(payload []byte, now time.Time) (int, []Msg, error) {
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i, sn := range s.dev.Sensors {
		v, ok := sensorValue(sn, m)
		if !ok {
			continue
		}
		s.raw[i] = int64(math.Round(v * float64(sn.Mult)))
		s.have[i] = true
		n++
	}
	changed := s.feedRelays(m, now)
	temps := s.devTempsOn()
	k, logs := s.feedDevThermo(m, now)
	if s.devTempsOn() != temps { // the device follows another sensor: out/meta names the other temperature
		logs = append(logs, Msg{Sub: "out/meta", Payload: s.meta(), Retained: true})
	}
	n += k
	changed = append(changed, logs...)
	for _, r := range s.dev.Relays {
		if _, ok := relayValue(r, m); ok {
			n++
		}
	}
	if n > 0 {
		s.last = now
	}
	return n, changed, nil
}

// GetRequest is the zigbee2mqtt /get payload that makes the device report again (nil = nothing to ask):
// the properties in Device.Get, else the relay properties.
func (s *State) GetRequest() map[string]any {
	props := s.dev.Get
	if len(props) == 0 {
		for _, r := range s.dev.Relays {
			props = append(props, r.Property)
		}
	}
	if len(props) == 0 {
		return nil
	}
	m := map[string]any{}
	for _, p := range props {
		m[p] = ""
	}
	return m
}

func number(m map[string]any, k string) (float64, bool) {
	switch v := m[k].(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

func sensorValue(sn Sensor, m map[string]any) (float64, bool) {
	if sn.Map != nil {
		t, ok := m[sn.Fields[0]].(string)
		if !ok {
			return 0, false
		}
		v, ok := sn.Map[t]
		return v / sn.Div, ok
	}
	hi, ok := number(m, sn.Fields[0])
	if !ok {
		return 0, false
	}
	raw := hi
	if len(sn.Fields) == 2 {
		lo, ok := number(m, sn.Fields[1])
		if !ok {
			return 0, false
		}
		raw = float64(uint32(uint16(hi))<<16 | uint32(uint16(lo)))
	} else if sn.Signed && hi >= 32768 && hi < 65536 {
		raw = hi - 65536
	}
	return raw / sn.Div, true
}

// format like DValue::format of donoff2: raw / mult with log10(mult) decimals.
func format(raw, mult int64) string {
	dec := 0
	for m := mult; m >= 10; m /= 10 {
		dec++
	}
	sign := ""
	a := raw
	if raw < 0 {
		sign, a = "-", -raw
	}
	if dec == 0 {
		return sign + strconv.FormatInt(a, 10)
	}
	return fmt.Sprintf("%s%d.%0*d", sign, a/mult, dec, a%mult)
}

// fresh: there is a value and the device spoke within Stale seconds. Caller holds mu.
func (s *State) fresh(i int, now time.Time) bool {
	return s.have[i] && now.Sub(s.last) <= time.Duration(s.dev.Stale)*time.Second && s.devTempOn(s.dev.Sensors[i].Name)
}

// text of sensor i, -127 in its format when it is missing or stale (the donoff "no sensor"). Caller holds mu.
func (s *State) text(i int, now time.Time) string {
	sn := s.dev.Sensors[i]
	if !s.fresh(i, now) {
		return format(-127*sn.Mult, sn.Mult)
	}
	return format(s.raw[i], sn.Mult)
}

// Meta is out/meta (retained), as donoff2 sends it on connect.
func (s *State) Meta() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.meta()
}

// meta: out/meta. Caller holds mu.
func (s *State) meta() string {
	type ms struct {
		Name string `json:"name"`
		Unit string `json:"unit"`
		Mult int64  `json:"mult"`
		Reg  int    `json:"reg"`
	}
	m := struct {
		Type     string `json:"type"`
		Link     string `json:"link"` // how the device reaches the bridge: zigbee or modbus
		Template string `json:"template,omitempty"`
		FW       string `json:"fw"`
		Relays   int    `json:"relays"`
		Sensors  []ms   `json:"sensors"`
		Thermo   string `json:"thermostat,omitempty"` // "device": the device regulates, the bridge sets its level
	}{Type: s.dev.Type, Link: "zigbee", Template: s.dev.Template, FW: s.fw, Relays: len(s.dev.Relays)}
	if s.dev.Modbus != nil {
		m.Link = "modbus"
	}
	for _, sn := range s.dev.Sensors {
		if s.devTempOn(sn.Name) { // a thermostat device: only the temperature of the sensor it follows
			m.Sensors = append(m.Sensors, ms{sn.Name, sn.Unit, sn.Mult, sn.Reg})
		}
	}
	if s.sched.Rsensor != "" {
		m.Sensors = append(m.Sensors, ms{"temp_remote", "C", 100, 168})
	}
	if s.dev.Thermostat != nil {
		m.Thermo = "device"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func hms(d time.Duration) string {
	t := int64(d / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", t/3600, t/60%60, t%60)
}

// Round is what donoff2 publishes every round: every sensor, its _json when fresh, the group JSON and time_up.
func (s *State) Round(now time.Time) []Msg {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost(now) { // a lost device is silent, as a donoff without a link: only out/status = offline
		return s.statusRound(now)
	}
	ts := s.local(now).Format("2006-01-02T15:04:05Z") // donoff2 prints the local time (tz) with a Z
	synced := s.Synced()
	var out []Msg
	for i, sn := range s.dev.Sensors {
		if !s.devTempOn(sn.Name) { // not in out/meta: the panel drops it
			continue
		}
		out = append(out, Msg{Sub: "out/sensors/" + sn.Name, Payload: s.text(i, now)})
		if !synced || !s.fresh(i, now) {
			continue
		}
		label := sn.Key
		j, _ := json.Marshal(struct {
			TS    string `json:"timestamp"`
			SType string `json:"s_type"`
			Name  string `json:"name"`
			Val   string `json:"val"`
			Mult  int64  `json:"mult"`
		}{ts, strconv.Itoa(sn.SType), label, strconv.FormatInt(s.raw[i], 10), sn.Mult})
		out = append(out, Msg{Sub: "out/sensors/" + sn.Name + "_json", Payload: string(j)})
	}
	if s.dev.Group != "" && synced {
		var b strings.Builder
		b.WriteString(`{"timestamp":"` + ts + `"`)
		for i, sn := range s.dev.Sensors {
			if !s.devTempOn(sn.Name) {
				continue
			}
			k, _ := json.Marshal(sn.Key)
			b.WriteString("," + string(k) + `:"` + s.text(i, now) + `"`)
		}
		b.WriteString("}")
		out = append(out, Msg{Sub: "out/sensors/" + s.dev.Group, Payload: b.String()})
	}
	out = append(out, s.statusRound(now)...)
	out = append(out, s.remoteRound(now, ts, synced)...)
	out = append(out, s.relayRound(now)...)
	out = append(out, Msg{Sub: "out/time_up", Payload: hms(now.Sub(s.started))})
	return out
}

// Command handles one in/params message with the donoff2 rules: questions ("sh x") have no anti-flood;
// anything else is a command, checked against FloodGap. r<N>1 / r<N>0 switch a relay through zigbee2mqtt
// (Reply.Set); name=value settings are not supported yet: "E:params error".
func (s *State) Command(in string, now time.Time) Reply {
	in = strings.TrimSpace(in)
	save := strings.HasSuffix(in, ";") // donoff2: ";" at the end saves a name=value setting
	in = strings.TrimSuffix(in, ";")
	if in == "" || s.Lost(now) { // a lost device does not answer, as a donoff without a link
		return Reply{Relay: -1}
	}
	if q, ok := strings.CutPrefix(in, "sh "); ok {
		return Reply{Info: s.show(strings.TrimSpace(q), now), Relay: -1}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmded && now.Sub(s.lastCmd) < FloodGap {
		return Reply{Info: "DDOS CHECK", Relay: -1}
	}
	s.cmded, s.lastCmd = true, now
	if r, ok := s.relayCommand(in, now); ok {
		return r
	}
	switch in {
	case "save": // the answers of donoff2 (ddevice.h)
		if err := s.save(); err != nil {
			log.Printf("%s save: %v", s.Prefix(), err)
			return Reply{Info: "E: not saved", Relay: -1}
		}
		return Reply{Info: "N: saved", Relay: -1}
	case "resethour1", "resethour2":
		i := int(in[len(in)-1] - '1')
		if i >= len(s.relays) {
			return Reply{Info: "I:R" + in[len(in)-1:] + "=DISABLED", Relay: -1}
		}
		s.relays[i].lastHour = noHour
		return Reply{Info: "I: R" + in[len(in)-1:] + " lschm last hour is reseted", Relay: -1}
	}
	if name, val, ok := strings.Cut(in, "="); ok && strings.TrimSpace(name) == "template" {
		return s.setTemplate(strings.TrimSpace(val), save)
	}
	if name, val, ok := strings.Cut(in, "="); ok {
		r, set, known := s.schedSet(strings.TrimSpace(name), strings.TrimSpace(val), now)
		if !known {
			return Reply{Info: "E:params error", Relay: -1}
		}
		if set && save {
			if err := s.save(); err != nil {
				r.Info += " (E:save " + err.Error() + ")"
			}
		}
		return r
	}
	return Reply{Info: "no command", Relay: -1}
}

func (s *State) show(what string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sn := range s.dev.Sensors {
		if what == sn.Name {
			return what + "=" + s.text(i, now)
		}
	}
	if a, ok := s.relayShow(what, now); ok {
		return a
	}
	if a := s.schedShow(what); a != "" {
		return a
	}
	if a := s.thermoShow(what, now); a != "" {
		return a
	}
	switch what {
	case "time":
		l := s.local(now) // as donoff2: its own clock, UTC + tz
		return fmt.Sprintf("I:S=%d,T=%d:%d:%d", b2i(s.Synced()), l.Hour(), l.Minute(), l.Year())
	case "devtype":
		return "devtype=" + s.dev.Type
	case "template", "templates":
		if s.dev.Template == "" {
			return "template=none"
		}
		return "template=" + s.dev.Template + ", templates=" + strings.Join(s.dev.TemplateNames(), ",")
	case "ver", "fw":
		return what + "=" + s.fw
	case "age": // seconds since the last zigbee2mqtt message
		if s.last.IsZero() {
			return "age=-1"
		}
		return "age=" + strconv.Itoa(int(now.Sub(s.last)/time.Second))
	case "source":
		return "source=zigbee2mqtt/" + s.dev.Z2M
	case "sensors":
		var n []string
		for _, sn := range s.dev.Sensors {
			n = append(n, sn.Name)
		}
		if s.sched.Rsensor != "" {
			n = append(n, "temp_remote")
		}
		return "sensors=" + strings.Join(n, ",")
	}
	return "E: sh param not recognized"
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// copy of a device whose sensors may change (a template), so that the devices do not share them
func (d *Device) copy() *Device {
	c := *d
	c.Sensors = append([]Sensor{}, d.Sensors...)
	return &c
}

// setTemplate: "template=<name>[;]" takes another layout of the values; ";" saves it for the next start.
// The values read with the old layout are dropped. Caller holds mu.
func (s *State) setTemplate(name string, save bool) Reply {
	if s.dev.Template == "" {
		return Reply{Info: "E:params error", Relay: -1}
	}
	if err := s.useTemplate(name); err != nil {
		return Reply{Info: "E:no such template, templates=" + strings.Join(s.dev.TemplateNames(), ","), Relay: -1}
	}
	r := Reply{Info: "N:template=" + name, Relay: -1, Meta: true}
	if save {
		if err := s.save(); err != nil {
			log.Printf("%s save: %v", s.Prefix(), err)
			r.Info += " (E:save " + err.Error() + ")"
		}
	}
	return r
}

// useTemplate switches the layout. Caller holds mu.
func (s *State) useTemplate(name string) error {
	if err := s.dev.ApplyTemplate(name); err != nil {
		return err
	}
	s.sched.Template = name
	s.raw, s.have = make([]int64, len(s.dev.Sensors)), make([]bool, len(s.dev.Sensors))
	return nil
}
