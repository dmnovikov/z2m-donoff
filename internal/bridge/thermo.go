package bridge

// Thermostat of relay 1, as donoff2 (drule.h DRuleHotter / DRuleCooler, dthermo.h, dremote.h):
// hotter=1 day/night levels (cschm1 says which hour is day), hotter=2 the level of every hour (tmatrix),
// cooler=1 one level. The value it follows is named by tsensor: a sensor of the device in C, or
// temp_remote, a temperature of another donoff device on the same broker (rsensor=<dev>/<value>).

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const tsensorDefault = "temp_out" // the value of the thermostat when tsensor is empty, as donoff2

// remoteState: temp_remote, read from /<user>/<dev>/out/sensors/<value> and /<user>/<dev>/out/status.
type remoteState struct {
	src     string // the rsensor these values belong to
	v       int64  // 1/100 C
	got     time.Time
	have    bool
	bad     bool // the source sent an error (-127, -128) or not a number
	offline bool
	problem int // the last reported problem: remoteWaiting...
}

const (
	remoteOK = iota
	remoteWaiting
	remoteOffline
	remoteStale
	remoteSourceError
)

var remoteText = [...]string{"N:temp_remote ok from ", "", "E:temp_remote source offline ", "E:temp_remote no data ", "E:temp_remote source error "}

// validSource: <dev>/<value>, letters, digits, '_' and '-' on both sides, as DSensorRemote::validSource.
func validSource(s string) bool {
	dev, val, ok := strings.Cut(s, "/")
	if !ok || dev == "" || val == "" || len(s) >= 32 {
		return false
	}
	for _, c := range dev + val {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// RemoteTopics: the topics of rsensor to subscribe to on the donoff broker, nil = none.
func (s *State) RemoteTopics() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sched.Rsensor == "" {
		return nil
	}
	dev, val, _ := strings.Cut(s.sched.Rsensor, "/")
	from := "/" + s.dev.User + "/" + dev + "/out/"
	return []string{from + "sensors/" + val, from + "status"}
}

// FeedRemote takes a message of a topic of RemoteTopics.
func (s *State) FeedRemote(topic string, p []byte, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remoteNow()
	if r == nil {
		return
	}
	dev, val, _ := strings.Cut(s.sched.Rsensor, "/")
	from := "/" + s.dev.User + "/" + dev + "/out/"
	switch topic {
	case from + "status":
		r.offline = string(p) == "offline"
	case from + "sensors/" + val:
		f, err := strconv.ParseFloat(strings.TrimSpace(string(p)), 64)
		r.got, r.have = now, true
		r.bad = err != nil || f <= -100 || f > 2000 // -127 no sensor, -128 not ready
		if !r.bad {
			r.v = int64(f*100 + 0.5*sign(f))
		}
	}
}

func sign(f float64) float64 {
	if f < 0 {
		return -1
	}
	return 1
}

// remoteNow: the state of temp_remote for the rsensor now (reset when rsensor changed), nil = no rsensor.
// Caller holds mu.
func (s *State) remoteNow() *remoteState {
	if s.sched.Rsensor == "" {
		return nil
	}
	if s.remote.src != s.sched.Rsensor {
		s.remote = remoteState{src: s.sched.Rsensor, problem: remoteWaiting}
	}
	return &s.remote
}

// remoteProblem of temp_remote now, as DSensorRemote::collect. Caller holds mu.
func (s *State) remoteProblem(now time.Time) int {
	r := s.remoteNow()
	switch {
	case r == nil || !r.have:
		return remoteWaiting
	case r.offline:
		return remoteOffline
	case now.Sub(r.got) > time.Duration(s.sched.Rtimeout)*time.Second:
		return remoteStale
	case r.bad:
		return remoteSourceError
	}
	return remoteOK
}

// remoteLog: the out/log line when the problem of temp_remote changed, "" = no change. Caller holds mu.
func (s *State) remoteLog(now time.Time) string {
	r := s.remoteNow()
	if r == nil {
		return ""
	}
	p := s.remoteProblem(now)
	if p == r.problem {
		return ""
	}
	r.problem = p
	if p == remoteWaiting {
		return ""
	}
	return remoteText[p] + r.src
}

// tempValue: the value named name in 1/100 C, ok = it is there and fresh. Caller holds mu.
func (s *State) tempValue(name string, now time.Time) (int64, bool, bool) {
	if name == "temp_remote" && s.sched.Rsensor != "" {
		ok := s.remoteProblem(now) == remoteOK
		return s.remote.v, ok, true
	}
	for i, sn := range s.dev.Sensors {
		if sn.Name == name && sn.Unit == "C" {
			return s.raw[i] * 100 / sn.Mult, s.fresh(i, now), true
		}
	}
	return 0, false, false
}

// tempNames: the values the thermostat can follow, as dthermo::list. Caller holds mu.
func (s *State) tempNames() []string {
	var n []string
	for _, sn := range s.dev.Sensors {
		if sn.Unit == "C" {
			n = append(n, sn.Name)
		}
	}
	if s.sched.Rsensor != "" {
		n = append(n, "temp_remote")
	}
	return n
}

func (s *State) tsensorWanted() string {
	if s.sched.Tsensor != "" {
		return s.sched.Tsensor
	}
	return tsensorDefault
}

func (s *State) thermostatOn() bool { return s.sched.Hotter != 0 || s.sched.Cooler != 0 }

func toLevel100(v int32) int64 {
	if v > -100 && v < 100 {
		return int64(v) * 100
	}
	return int64(v)
}

func toDelta100(v int32) int64 {
	if v < 50 {
		return int64(v) * 10
	}
	return int64(v)
}

// dayNight: the level setting by the custom scheme 99 (cschm1): day dtempl, night ntempl, no clock ctempl.
func (s *State) dayNight(synced bool, h int) int32 {
	switch s.sched.hourBit(99, synced, h) {
	case 1:
		return s.sched.Dtempl
	case 0:
		return s.sched.Ntempl
	}
	return s.sched.Ctempl
}

// hotLevel: the level setting of hotter now, as "sh hot" of donoff2.
func (s *State) hotLevel(synced bool, h int) int32 {
	if s.sched.Hotter != 2 {
		return s.dayNight(synced, h)
	}
	if !synced {
		return s.sched.Ctempl
	}
	return s.sched.Tmatrix[h]
}

// thermoTick: the thermostat rule once. Caller holds mu.
func (s *State) thermoTick(now time.Time, synced bool, h int) []Reply {
	if s.dev.Thermostat != nil || len(s.relays) == 0 || !s.relays[0].known { // a thermostat device: devthermo.go
		return nil
	}
	hot := s.sched.Hotter == 1 || s.sched.Hotter == 2
	cool := s.sched.Cooler != 0
	if !hot && !cool {
		return nil
	}
	name := "cooler"
	if hot {
		name = "hotter"
	}
	if s.sched.Lschm[0] > 0 { // a schedule and a thermostat do not share a relay
		s.sched.Hotter, s.sched.Cooler = 0, 0
		return []Reply{{Info: "E:ignore " + name + ", lschm,aofs", Relay: -1}}
	}
	drive := func(on bool, reason string) []Reply {
		if a, ok := s.drive(0, on, reason, now); ok {
			return []Reply{a}
		}
		return nil
	}
	t, ok, _ := s.tempValue(s.tsensorWanted(), now)
	if !ok {
		if hot {
			return drive(false, "hotter, sensor not ready")
		}
		return drive(false, "cooler, sensor err")
	}
	delta := toDelta100(s.sched.Tdelta)
	if hot {
		level := toLevel100(s.hotLevel(synced, h))
		switch {
		case t < level:
			return drive(true, name)
		case t >= level+delta:
			return drive(false, name)
		}
		return nil
	}
	level := toLevel100(s.dayNight(synced, h))
	switch {
	case t > level:
		return drive(true, name)
	case t <= level-delta:
		return drive(false, name)
	}
	return nil
}

func (s *State) levelsText() string {
	c := s.sched
	return "C=" + itoa(c.Ctempl) + ",D=" + itoa(c.Dtempl) + ",N=" + itoa(c.Ntempl) + " dT=" + itoa(c.Tdelta)
}

func itoa(v int32) string { return strconv.Itoa(int(v)) }

// thermoSet: the thermostat settings that are not plain numbers. ok = the name is one of them. Caller holds mu.
func (s *State) thermoSet(name, val string, now time.Time) (r Reply, set, ok bool) {
	r.Relay = -1
	if name == "tsensor" && s.dev.Thermostat != nil {
		r, set = s.devTsensor(val, now)
		return r, set, true
	}
	if name == "rsensor" && s.dev.Thermostat != nil {
		r.Info = "E:the thermostat of the device follows its own sensor"
		return r, false, true
	}
	switch name {
	case "tmatrix": // tmatrix=22 (all hours) or tmatrix=<hour>:<level>
		hs, vs, colon := strings.Cut(val, ":")
		if !colon {
			hs, vs = "", val
		}
		v, err := strconv.Atoi(vs)
		h, err2 := strconv.Atoi(hs)
		if err != nil || v < -5000 || v > 10000 || colon && (err2 != nil || h < 0 || h > 23) {
			r.Info = "E:params error"
			return r, false, true
		}
		if !colon {
			for i := range s.sched.Tmatrix {
				s.sched.Tmatrix[i] = int32(v)
			}
			r.Info = "N: ALLMATRIX=" + strconv.Itoa(v)
		} else {
			s.sched.Tmatrix[h] = int32(v)
			r.Info = "N:V[" + hs + "]=" + strconv.Itoa(v)
		}
		return r, true, true
	case "atempl", "atemp":
		v, err := strconv.Atoi(val)
		if err != nil {
			r.Info = "E:not set, INT wait"
			return r, false, true
		}
		if v < -5000 || v > 10000 {
			r.Info = "E:params error"
			return r, false, true
		}
		s.sched.Ctempl, s.sched.Dtempl, s.sched.Ntempl = int32(v), int32(v), int32(v)
		r.Info = "N:" + s.levelsText()
		return r, true, true
	case "termostat", "thermostat":
		if val != "0" {
			r.Info = "E:params error, only termostat=0"
			return r, false, true
		}
		s.sched.Hotter, s.sched.Cooler = 0, 0
		s.offFromPublisher(&r, now)
		r.Info = "N:termostat=0"
		return r, true, true
	case "tsensor": // tsensor=<value in C>; tsensor=- back to the default
		v := val
		if v == "-" {
			v = ""
		}
		if v == "rsensor" || v == "remote" { // the remote sensor by the name of its setting
			v = "temp_remote"
		}
		w := v
		if w == "" {
			w = tsensorDefault
		}
		if len(v) >= 16 {
			r.Info = "E:params error"
			return r, false, true
		}
		if _, _, found := s.tempValue(w, now); !found {
			r.Info = "E:no such sensor, tsensors=" + strings.Join(s.tempNames(), ",")
			if w == "temp_remote" {
				r.Info = "E:no such sensor, rsensor=dev/value first"
			}
			return r, false, true
		}
		s.sched.Tsensor = v
		r.Info = "N:tsensor=" + w
		return r, true, true
	case "rsensor": // rsensor=<dev>/<value>; rsensor=- none. Unlike donoff2 it works at once, no reset.
		v := val
		if v == "-" {
			v = ""
		}
		if v != "" && !validSource(v) {
			r.Info = "E:params error, rsensor=dev/value"
			return r, false, true
		}
		if dev, _, _ := strings.Cut(v, "/"); v != "" && dev == s.dev.DevID {
			r.Info = "E:rsensor of itself"
			return r, false, true
		}
		s.sched.Rsensor = v
		if v == "" {
			v = "-"
		}
		r.Info = "N:rsensor=" + v
		return r, true, true
	}
	return r, false, false
}

// offFromPublisher: relay 1 off, as relayOff(0, "from publisher") of donoff2. Caller holds mu.
func (s *State) offFromPublisher(r *Reply, now time.Time) {
	if s.dev.Thermostat != nil {
		s.devOff(r, now)
		return
	}
	if len(s.dev.Relays) == 0 {
		return
	}
	if a, ok := s.drive(0, false, "from publisher", now); ok {
		r.Set, r.Relay = a.Set, a.Relay
	}
}

// thermoShow: sh of a thermostat setting, "" = not one of them. Caller holds mu.
func (s *State) thermoShow(what string, now time.Time) string {
	switch what {
	case "tls", "tlevels":
		return s.levelsText()
	case "tdevice":
		return s.devThermoShow(now)
	}
	if s.dev.Thermostat != nil {
		if a := s.devTsensorShow(what); a != "" {
			return a
		}
	}
	switch what {
	case "termostat", "thermostat":
		return "termostat=" + strconv.Itoa(b2i(s.thermostatOn()))
	case "tsensor":
		w := s.tsensorWanted()
		if _, _, found := s.tempValue(w, now); !found {
			return "tsensor=" + w + " (no such sensor)"
		}
		return "tsensor=" + w
	case "tsensors":
		return "tsensors=" + strings.Join(s.tempNames(), ",")
	case "tmatrix":
		var b []string
		for _, v := range s.sched.Tmatrix {
			b = append(b, itoa(v))
		}
		return "tmatrix=" + strings.Join(b, ",")
	case "rsensor":
		if s.sched.Rsensor == "" {
			return "rsensor=-"
		}
		// the value as received, to compare with the source: rsensor=napic/temp_out, val=21.50, age=4s
		t := "rsensor=" + s.sched.Rsensor
		r := s.remoteNow()
		if r == nil || !r.have {
			return t + ", no data yet"
		}
		if r.bad {
			t += ", val=error"
		} else {
			t += ", val=" + format(r.v, 100)
		}
		t += ", age=" + strconv.Itoa(int(now.Sub(r.got)/time.Second)) + "s"
		switch s.remoteProblem(now) {
		case remoteOffline:
			t += ", source offline"
		case remoteStale:
			t += ", stale"
		case remoteSourceError:
			t += ", source error"
		}
		return t
	case "temp_remote":
		if s.sched.Rsensor != "" {
			return "temp_remote=" + s.remoteText(now)
		}
	}
	return ""
}

// remoteText: temp_remote as donoff2 publishes it, -127.00 when lost. Caller holds mu.
func (s *State) remoteText(now time.Time) string {
	if s.remoteProblem(now) != remoteOK {
		return format(-12700, 100)
	}
	return format(s.remote.v, 100)
}

// remoteRound: out/sensors/temp_remote and its _json, as the other sensors. Caller holds mu.
func (s *State) remoteRound(now time.Time, ts string, synced bool) []Msg {
	if s.sched.Rsensor == "" {
		return nil
	}
	out := []Msg{{Sub: "out/sensors/temp_remote", Payload: s.remoteText(now)}}
	if synced && s.remoteProblem(now) == remoteOK {
		j, _ := json.Marshal(struct {
			TS    string `json:"timestamp"`
			SType string `json:"s_type"`
			Name  string `json:"name"`
			Val   string `json:"val"`
			Mult  int64  `json:"mult"`
		}{ts, "1", "temp_remote", strconv.FormatInt(s.remote.v, 10), 100})
		out = append(out, Msg{Sub: "out/sensors/temp_remote_json", Payload: string(j)})
	}
	return out
}
