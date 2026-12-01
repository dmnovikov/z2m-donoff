package bridge

import (
	"encoding/json"
	"fmt"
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

	mu      sync.Mutex
	raw     []int64 // donoff raw values, by sensor
	have    []bool
	last    time.Time // the last zigbee2mqtt message
	lastCmd time.Time
	cmded   bool
}

// NewState for one device; fw goes to out/meta.
func NewState(d *Device, fw string, now time.Time) *State {
	return &State{dev: d, fw: fw, started: now, Synced: ClockSynced, raw: make([]int64, len(d.Sensors)), have: make([]bool, len(d.Sensors))}
}

// Prefix of the device topics: /<user>/<dev_id>/
func (s *State) Prefix() string { return "/" + s.dev.User + "/" + s.dev.DevID + "/" }

// Feed takes one zigbee2mqtt message of the device. Fields that are missing or not numbers keep the old value.
// It returns how many sensors were updated.
func (s *State) Feed(payload []byte, now time.Time) (int, error) {
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return 0, err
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
	if n > 0 {
		s.last = now
	}
	return n, nil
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
	return s.have[i] && now.Sub(s.last) <= time.Duration(s.dev.Stale)*time.Second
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
	type ms struct {
		Name string `json:"name"`
		Unit string `json:"unit"`
		Mult int64  `json:"mult"`
		Reg  int    `json:"reg"`
	}
	m := struct {
		Type    string `json:"type"`
		FW      string `json:"fw"`
		Relays  int    `json:"relays"`
		Sensors []ms   `json:"sensors"`
	}{Type: s.dev.Type, FW: s.fw}
	for _, sn := range s.dev.Sensors {
		m.Sensors = append(m.Sensors, ms{sn.Name, sn.Unit, sn.Mult, sn.Reg})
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
	ts := now.Format("2006-01-02T15:04:05Z") // donoff2 prints the local time with a Z
	synced := s.Synced()
	var out []Msg
	for i, sn := range s.dev.Sensors {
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
			k, _ := json.Marshal(sn.Key)
			b.WriteString("," + string(k) + `:"` + s.text(i, now) + `"`)
		}
		b.WriteString("}")
		out = append(out, Msg{Sub: "out/sensors/" + s.dev.Group, Payload: b.String()})
	}
	out = append(out, Msg{Sub: "out/time_up", Payload: hms(now.Sub(s.started))})
	return out
}

// Command handles one in/params message and returns the out/info answer ("" = no answer),
// with the donoff2 rules: questions ("sh x") have no anti-flood; anything else is a command, checked
// against FloodGap; this device has nothing to set, so name=value is "E:params error".
func (s *State) Command(in string, now time.Time) string {
	in = strings.TrimSpace(in)
	in = strings.TrimSuffix(in, ";")
	if in == "" {
		return ""
	}
	if q, ok := strings.CutPrefix(in, "sh "); ok {
		return s.show(strings.TrimSpace(q), now)
	}
	s.mu.Lock()
	flood := s.cmded && now.Sub(s.lastCmd) < FloodGap
	if !flood {
		s.cmded, s.lastCmd = true, now
	}
	s.mu.Unlock()
	if flood {
		return "DDOS CHECK"
	}
	if strings.Contains(in, "=") {
		return "E:params error"
	}
	return "no command"
}

func (s *State) show(what string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sn := range s.dev.Sensors {
		if what == sn.Name {
			return what + "=" + s.text(i, now)
		}
	}
	switch what {
	case "time":
		return fmt.Sprintf("I:S=%d,T=%d:%d:%d", b2i(s.Synced()), now.Hour(), now.Minute(), now.Year())
	case "devtype":
		return "devtype=" + s.dev.Type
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
