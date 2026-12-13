package bridge

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Param is one setting of the device written through zigbee2mqtt: "<name>=<value>" in in/params sends
// {"<property>": value} to zigbee2mqtt/<dev>/set, as a thermostat setpoint (tset=22.5) or its preset.
// A number when Values is empty (Min..Max, a multiple of Step from Min if Step is set), else one of Values.
type Param struct {
	Name     string   `json:"name"`             // the command: tset -> tset=22.5, sh tset
	Property string   `json:"property"`         // zigbee2mqtt property: current_heating_setpoint
	Min      float64  `json:"min,omitempty"`    //
	Max      float64  `json:"max,omitempty"`    //
	Step     float64  `json:"step,omitempty"`   // 0 = any value of Min..Max
	Unit     string   `json:"unit,omitempty"`   // for sh params and out/meta
	Values   []string `json:"values,omitempty"` // an enum: the zigbee2mqtt values as they are
}

// paramState: the last value the device told, and a command waiting for its confirmation. Caller holds mu.
type paramState struct {
	known   bool
	val     any // float64 or string, as zigbee2mqtt sent it
	pending bool
	want    any
	sentAt  time.Time
}

// reservedNames: settings of the bridge itself, a param may not take them.
var reservedNames = []string{"template", "save", "resethour1", "resethour2", "om1", "om2",
	"tmatrix", "atempl", "atemp", "termostat", "thermostat", "tsensor", "rsensor", "params"}

func (p *Param) numeric() bool { return len(p.Values) == 0 }

// checkParams: names unique and free, a property each, a sane range. relays and sensors: names already taken.
func checkParams(list []Param, taken map[string]bool) error {
	names := map[string]bool{}
	for i := range list {
		p := &list[i]
		if !nameRe.MatchString(p.Name) || names[p.Name] || taken[p.Name] || findParam(p.Name) != nil {
			return fmt.Errorf("param %d: bad, repeated or reserved name %q", i, p.Name)
		}
		for _, r := range reservedNames {
			if p.Name == r {
				return fmt.Errorf("param %d: %q is a setting of the bridge", i, p.Name)
			}
		}
		if len(p.Name) == 2 && p.Name[0] == 'r' && p.Name[1] >= '0' && p.Name[1] <= '9' {
			return fmt.Errorf("param %d: %q is a relay name", i, p.Name)
		}
		names[p.Name] = true
		if p.Property == "" {
			return fmt.Errorf("param %s: no property", p.Name)
		}
		if p.numeric() {
			if !(p.Min < p.Max) || p.Step < 0 {
				return fmt.Errorf("param %s: needs min < max and step >= 0, or values", p.Name)
			}
		} else if p.Min != 0 || p.Max != 0 || p.Step != 0 {
			return fmt.Errorf("param %s: values or min/max, not both", p.Name)
		}
	}
	return nil
}

// paramValue: what the text means for the param, or the error answer.
func paramValue(p *Param, text string) (any, string) {
	if !p.numeric() {
		for _, v := range p.Values {
			if strings.EqualFold(text, v) {
				return v, ""
			}
		}
		return nil, "E:not set, " + strings.Join(p.Values, "|") + " wait"
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(text, ",", "."), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, "E:not set, NUMBER wait"
	}
	if v < p.Min-1e-9 || v > p.Max+1e-9 {
		return nil, "E:not set, " + paramRange(p) + " wait"
	}
	if p.Step > 0 {
		n := (v - p.Min) / p.Step
		if math.Abs(n-math.Round(n)) > 1e-6 {
			return nil, "E:not set, step " + fnum(p.Step)
		}
		v = p.Min + math.Round(n)*p.Step
		v = math.Round(v*1e6) / 1e6
	}
	return v, ""
}

func paramRange(p *Param) string {
	if !p.numeric() {
		return strings.Join(p.Values, "|")
	}
	r := fnum(p.Min) + ".." + fnum(p.Max)
	if p.Step > 0 {
		r += "/" + fnum(p.Step)
	}
	return r
}

func fnum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func ptext(v any) string {
	if f, ok := v.(float64); ok {
		return fnum(f)
	}
	return fmt.Sprint(v)
}

func sameValue(a, b any) bool {
	fa, oka := a.(float64)
	fb, okb := b.(float64)
	if oka && okb {
		return math.Abs(fa-fb) < 1e-6
	}
	return !oka && !okb && fmt.Sprint(a) == fmt.Sprint(b)
}

// paramCommand handles <param>=<value>. ok = the name is a param. Caller holds mu.
func (s *State) paramCommand(name, text string, now time.Time) (Reply, bool) {
	for i := range s.dev.Params {
		p := &s.dev.Params[i]
		if p.Name != name {
			continue
		}
		v, e := paramValue(p, strings.TrimSpace(text))
		if e != "" {
			return Reply{Info: e, Relay: -1}, true
		}
		st := &s.params[i]
		st.pending, st.want, st.sentAt = true, v, now
		return Reply{Set: map[string]any{p.Property: v}, Relay: -1, Param: p.Name}, true
	}
	return Reply{}, false
}

// feedParams takes the param values of a message; the answer I:<name>=<value> of a command now carried out.
// Caller holds mu.
func (s *State) feedParams(m map[string]any) (out []Msg, n int) {
	for i := range s.dev.Params {
		p := &s.dev.Params[i]
		raw, ok := m[p.Property]
		if !ok {
			continue
		}
		var v any
		switch x := raw.(type) {
		case float64:
			v = x
		case string:
			v = x
			if p.numeric() {
				f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
				if err != nil {
					continue
				}
				v = f
			}
		case bool:
			v = strconv.FormatBool(x)
		default:
			continue
		}
		n++
		st := &s.params[i]
		st.known, st.val = true, v
		if st.pending && sameValue(st.want, v) {
			st.pending = false
			out = append(out, Msg{Sub: "out/info", Payload: "I:" + p.Name + "=" + ptext(v)})
		}
	}
	return out, n
}

// ParamUnconfirmed: the error for the param if its command was not confirmed in ConfirmWait, else "".
func (s *State) ParamUnconfirmed(name string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.dev.Params {
		if s.dev.Params[i].Name != name {
			continue
		}
		st := &s.params[i]
		if !st.pending || now.Sub(st.sentAt) < ConfirmWait {
			return ""
		}
		st.pending = false
		return "E:" + name + " no answer from zigbee"
	}
	return ""
}

// paramShow: sh <param> -> <name>=<value> (UNKNOWN before the device told it); sh params -> the list.
// Caller holds mu.
func (s *State) paramShow(what string, now time.Time) string {
	if what == "params" {
		var l []string
		for i := range s.dev.Params {
			p := &s.dev.Params[i]
			l = append(l, p.Name+"("+paramRange(p)+p.Unit+")")
		}
		if len(l) == 0 {
			return "params=none"
		}
		return "params=" + strings.Join(l, ",")
	}
	for i := range s.dev.Params {
		if s.dev.Params[i].Name != what {
			continue
		}
		if !s.params[i].known || s.lost(now) {
			return what + "=UNKNOWN"
		}
		return what + "=" + ptext(s.params[i].val)
	}
	return ""
}
