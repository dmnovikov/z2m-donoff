package bridge

// Relay by the clock, as donoff2 (drule.h DRuleSchedule, DRuleAutoStop; dcommands.h the settings).
// A Zigbee device has no clock rules of its own, so the bridge runs them and sends r11/r10 itself.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// kPresets: schemes 1..20 of donoff2, bit (23 - h) is hour h.
var kPresets = [20]uint32{
	0b000000000000000000000000, 0b111111111111111111111111, 0b000000000000000000001111,
	0b111111000000000000111111, 0b000000011111111111111110, 0b000001111111111111111110,
	0b000000111100000000111110, 0b000011111000000000111110, 0b010101010101010101010101,
	0b101010101010101010101010, 0b111111111111000000001111, 0b001001001001001001001001,
	0b000100010001000100010001, 0b000010000100001000010001, 0b000000010000000100000001,
	0b000000000010000000000001, 0b000000000000000000000010, 0b111111111110000000000011,
	0b001111111111111000000000, 0b000000111100000000111111}

// Schedule settings of one device: two schedules (relays 1 and 2), as donoff2. Saved with ";" or "save".
type Schedule struct {
	Lschm  [2]int32  `json:"lschm"`  // 0 none, 1..20 presets, 99 cschm1, 100 cschm2
	Aofs   [2]int32  `json:"aofs"`   // seconds 0..1200: any "on" ends after so long; with a scheme, once per hour
	NoSync [2]int32  `json:"nosync"` // a scheme without a synced clock: 0 relay off, 1 relay on
	Cschm  [2]uint32 `json:"cschm"`  // custom schemes 99 and 100
	TZ     int32     `json:"tz"`     // hours from UTC for the hour of the schemes
}

func defaultSchedule() Schedule {
	return Schedule{Cschm: [2]uint32{0b000000000011111111111100, 0b111111111111100000000000}, TZ: 3}
}

func validScheme(n int64) bool { return (n >= 0 && n <= 20) || n == 99 || n == 100 }

// hourBit: 1 on, 0 off, -1 unknown (no clock), as dscheme::at.
func (sc *Schedule) hourBit(n int32, synced bool, hour int) int {
	switch {
	case n == 1:
		return 0
	case n == 2:
		return 1
	case !synced:
		return -1
	}
	var bits uint32
	switch {
	case n == 99:
		bits = sc.Cschm[0]
	case n == 100:
		bits = sc.Cschm[1]
	case n >= 3 && n <= 20:
		bits = kPresets[n-1]
	default:
		return -1
	}
	return int(bits>>(23-hour)) & 1
}

func bitsText(bits uint32) string {
	var b strings.Builder
	for i := 0; i < 24; i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteByte("01"[bits>>(23-i)&1])
	}
	return b.String()
}

// schedParam: the name (or alias) of a plain setting -> what it points to, its limits, its relay.
type schedParam struct {
	names  []string
	v      func(*Schedule) *int32
	lo, hi int64
	scheme bool // must be a valid scheme number; 0 turns its relay off
	relay  int
}

var schedParams = []schedParam{
	{[]string{"aofs", "aofs1"}, func(s *Schedule) *int32 { return &s.Aofs[0] }, 0, 1200, false, 0},
	{[]string{"aofs2", "a2ofs"}, func(s *Schedule) *int32 { return &s.Aofs[1] }, 0, 1200, false, 1},
	{[]string{"lschm", "lschm1", "schm1"}, func(s *Schedule) *int32 { return &s.Lschm[0] }, 0, 100, true, 0},
	{[]string{"lschm2", "l2schm", "schm2"}, func(s *Schedule) *int32 { return &s.Lschm[1] }, 0, 100, true, 1},
	{[]string{"nosync1"}, func(s *Schedule) *int32 { return &s.NoSync[0] }, 0, 1, false, 0},
	{[]string{"nosync2"}, func(s *Schedule) *int32 { return &s.NoSync[1] }, 0, 1, false, 1},
	{[]string{"tz"}, func(s *Schedule) *int32 { return &s.TZ }, -15, 15, false, -1},
}

func findParam(name string) *schedParam {
	for i := range schedParams {
		for _, n := range schedParams[i].names {
			if n == name {
				return &schedParams[i]
			}
		}
	}
	return nil
}

// hour of the schemes: UTC + tz, as the clock of donoff2.
func (s *State) hour(now time.Time) int {
	return now.UTC().Add(time.Duration(s.sched.TZ) * time.Hour).Hour()
}

// LoadSchedule reads the saved settings of the device, if any.
func (s *State) LoadSchedule(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store = path
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	sc := defaultSchedule()
	if err := json.Unmarshal(b, &sc); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	s.sched = sc
	return nil
}

// save writes the settings atomically. Caller holds mu.
func (s *State) save() error {
	if s.store == "" {
		return nil
	}
	b, _ := json.MarshalIndent(s.sched, "", "  ")
	if err := os.MkdirAll(filepath.Dir(s.store), 0o755); err != nil {
		return err
	}
	tmp := s.store + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.store)
}

// schedSet: name=value of a schedule setting. ok = the name is one of them. Caller holds mu.
// The answers are those of donoff2: N:<name>=<v>, N:V[h]=v, N:CCSCM1=1, N:ONOFFMATRIX saved, E:...
func (s *State) schedSet(name, val string, now time.Time) (r Reply, set, ok bool) {
	r.Relay = -1
	if name == "cschm1" || name == "cschm2" {
		i := int(name[5] - '1')
		bits := &s.sched.Cschm[i]
		if val == "0" || val == "1" {
			*bits = 0
			if val == "1" {
				*bits = 0xFFFFFF
			}
			r.Info = fmt.Sprintf("N:CCSCM%d=%s", i+1, val)
			return r, true, true
		}
		hs, vs, colon := strings.Cut(val, ":")
		h, e1 := strconv.Atoi(hs)
		v, e2 := strconv.Atoi(vs)
		if !colon || e1 != nil || e2 != nil || h < 0 || h > 23 || v < 0 || v > 1 {
			r.Info = "E:params error"
			return r, false, true
		}
		if v == 1 {
			*bits |= 1 << (23 - h)
		} else {
			*bits &^= 1 << (23 - h)
		}
		r.Info = fmt.Sprintf("N:V[%d]=%d", h, v)
		return r, true, true
	}
	if name == "om1" || name == "om2" {
		if len(val) != 24 || strings.Trim(val, "01") != "" {
			r.Info = "E:Var error"
			return r, false, true
		}
		var b uint32
		for _, c := range val {
			b = b<<1 | uint32(c-'0')
		}
		s.sched.Cschm[name[2]-'1'] = b
		r.Info = "N:ONOFFMATRIX saved"
		return r, true, true
	}
	p := findParam(name)
	if p == nil {
		return r, false, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
	if err != nil {
		r.Info = "E:not set, INT wait"
		if p.hi == 1 {
			r.Info = "E:not set, 01 wait"
		}
		return r, false, true
	}
	if v < p.lo || v > p.hi || (p.scheme && !validScheme(v)) {
		r.Info = "E:params error"
		return r, false, true
	}
	*p.v(&s.sched) = int32(v)
	r.Info = "N:" + name + "=" + strconv.FormatInt(v, 10)
	if p.scheme && v == 0 && p.relay < len(s.dev.Relays) { // lschm=0: the relay goes off
		if a, ok := s.drive(p.relay, false, "lschm or hotter=0", now); ok {
			r.Set, r.Relay = a.Set, a.Relay
		}
	}
	if p.scheme && v > 0 && p.relay < len(s.relays) {
		s.relays[p.relay].lastHour = noHour
	}
	return r, true, true
}

// schedShow: sh of a schedule setting, "" = not one of them. Caller holds mu.
func (s *State) schedShow(what string) string {
	if p := findParam(what); p != nil {
		return what + "=" + strconv.Itoa(int(*p.v(&s.sched)))
	}
	switch what {
	case "schma", "schma1":
		return fmt.Sprintf("%s=%d:%d", what, s.sched.Lschm[0], s.sched.Aofs[0])
	case "schma2":
		return fmt.Sprintf("%s=%d:%d", what, s.sched.Lschm[1], s.sched.Aofs[1])
	case "cschm1":
		return bitsText(s.sched.Cschm[0])
	case "cschm2":
		return bitsText(s.sched.Cschm[1])
	}
	return ""
}

const noHour = 24

// drive asks for relay i to be on/off for a reason, unless it is there already or a command waits.
// Caller holds mu.
func (s *State) drive(i int, on bool, reason string, now time.Time) (Reply, bool) {
	st := &s.relays[i]
	if !st.known || st.pending || st.on == on {
		return Reply{}, false
	}
	if st.autoFail && now.Sub(st.autoAt) < ConfirmWait*6 && st.autoWant == on {
		return Reply{}, false // the device did not follow this a moment ago: do not flood it
	}
	st.autoAt, st.autoWant = now, on
	r := s.dev.Relays[i]
	v := r.Off
	if on {
		v = r.On
	}
	st.pending, st.want, st.sentAt, st.reason, st.silent = true, on, now, reason, true
	return Reply{Set: map[string]any{r.Property: v}, Relay: i}, true
}

// Tick runs the clock rules once (call it every second): the schedule, then aofs. It returns the
// commands to send to zigbee2mqtt.
func (s *State) Tick(now time.Time) []Reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	synced := s.Synced()
	h := s.hour(now)
	var out []Reply
	for i := 0; i < len(s.dev.Relays) && i < 2; i++ {
		st := &s.relays[i]
		if !st.known {
			continue
		}
		if !st.ticked { // as donoff2: "had time" is what the clock was when the rule began
			st.ticked, st.hadTime = true, synced
		}
		if n := s.sched.Lschm[i]; n > 0 {
			if !st.hadTime && synced && n == 2 {
				st.lastHour = h // the clock jumped: not a new hour
			}
			bit := s.sched.hourBit(n, synced, h)
			if bit < 0 {
				if s.sched.NoSync[i] == 0 {
					if a, ok := s.drive(i, false, "lschm, no time sync", now); ok {
						out = append(out, a)
					}
					st.hadTime = synced
					continue
				}
				bit = 1
			}
			switch {
			case bit == 0:
				st.lastHour = noHour
				if a, ok := s.drive(i, false, "lschm,off", now); ok {
					out = append(out, a)
				}
			case st.on:
				st.lastHour = h
			case st.lastHour != h || s.sched.Aofs[i] == 0:
				st.lastHour = h
				if a, ok := s.drive(i, true, "lschm,on", now); ok {
					out = append(out, a)
				}
			}
		}
		st.hadTime = synced
		if sec := s.sched.Aofs[i]; sec > 0 && st.on && now.Sub(st.since) > time.Duration(sec)*time.Second {
			if a, ok := s.drive(i, false, "aofs,off", now); ok {
				out = append(out, a)
			}
		}
	}
	return out
}
