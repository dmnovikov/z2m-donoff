package bridge

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ConfirmWait: a relay command not confirmed by zigbee2mqtt within this time is reported as an error.
const ConfirmWait = 5 * time.Second

// relayState of one relay. Caller holds State.mu.
type relayState struct {
	known   bool      // the device has told its state
	on      bool      //
	since   time.Time // the last change (or the first message)
	pending bool      // a command is waiting for the confirmation
	want    bool      //
	sentAt  time.Time //
	reason  string    // why the command was sent: goes to out/log with the change, as donoff2
	silent  bool      // the bridge's own command (schedule, aofs): no I:R1= answer in out/info

	lastHour int       // the hour the schedule last turned the relay on (aofs: once per hour), noHour = none
	hadTime  bool      // the clock was synced at the last Tick
	ticked   bool      // Tick has run: hadTime means something
	autoAt   time.Time // the last command of the clock rules
	autoWant bool      //
	autoFail bool      // that command was not confirmed
}

// Reply of a command: the out/info answer and, for a relay command, what to publish to zigbee2mqtt/<dev>/set.
// A relay command has no answer at once: it comes when the device reports the new state (feedRelays),
// or E:R<N> no answer from zigbee after ConfirmWait (Unconfirmed).
type Reply struct {
	Info  string         // "" = no answer now
	Set   map[string]any // nil = nothing to send
	Relay int            // index of the relay waiting for the confirmation, -1 = none
	Log   string         // a line for out/log, "" = none
	Meta  bool           // out/meta changed (another template): publish it again
}

// relayValue reads the relay property of a zigbee2mqtt message: On/Off strings, or a bool.
func relayValue(r Relay, m map[string]any) (on, ok bool) {
	switch v := m[r.Property].(type) {
	case string:
		if v == r.On || slices.Contains(strings.Split(r.On, "|"), v) { // "heat|cool": either is on
			return true, true
		}
		if v == r.Off {
			return false, true
		}
	case bool:
		return v, true
	}
	return false, false
}

// feedRelays takes the relay states of a message; it returns the out/relays messages of the relays that
// changed, to be published at once (donoff2 publishRelayChanges), and for a relay command that the device
// has now carried out, its out/info answer read from the device state: I:R1=ON / I:R1=OFF, as sh r1.
// Caller holds mu.
func (s *State) feedRelays(m map[string]any, now time.Time) (changed []Msg) {
	for i, r := range s.dev.Relays {
		on, ok := relayValue(r, m)
		if !ok {
			continue
		}
		st := &s.relays[i]
		if !st.known || st.on != on {
			st.since = now
			changed = append(changed, Msg{Sub: "out/relays/" + r.Name, Payload: b01(on)})
			if st.known { // "L:r1:ON, lschm,on" as donoff2; a change nobody here asked for came from the device
				reason := "zigbee"
				if st.pending && st.want == on {
					reason = st.reason
				}
				changed = append(changed, Msg{Sub: "out/log", Payload: "L:" + r.Name + ":" + onOff(on) + ", " + reason})
			}
		}
		st.known, st.on = true, on
		if st.pending && st.want == on {
			st.pending, st.autoFail = false, false
			if !st.silent {
				a, _ := s.relayShow(r.Name, now)
				changed = append(changed, Msg{Sub: "out/info", Payload: a})
			}
		}
	}
	return changed
}

// relayCommand handles r<N>1 / r<N>0. ok = the text is a relay command. Caller holds mu.
func (s *State) relayCommand(in string, now time.Time) (Reply, bool) {
	if len(in) != 3 || in[0] != 'r' || in[1] < '1' || in[1] > '9' || (in[2] != '0' && in[2] != '1') {
		return Reply{}, false
	}
	i := int(in[1] - '1')
	if i >= len(s.dev.Relays) {
		return Reply{Info: "I:R" + in[1:2] + "=DISABLED", Relay: -1}, true
	}
	if s.dev.Relays[i].ReadOnly {
		return Reply{Info: "E:R" + in[1:2] + " is the heater of the thermostat, hotter=1 or termostat=0", Relay: -1}, true
	}
	if i == 0 && s.thermostatOn() { // relay 1 belongs to the thermostat: no manual switching, as donoff2
		return Reply{Info: "E: R1 by termostat, hotter=0 or cooler=0 first", Relay: -1}, true
	}
	r := s.dev.Relays[i]
	want := in[2] == '1'
	v := r.Off
	if want {
		v = r.On
	}
	st := &s.relays[i]
	st.pending, st.want, st.sentAt, st.reason, st.silent = true, want, now, "from publisher", false
	return Reply{Set: map[string]any{r.Property: v}, Relay: i}, true
}

// Unconfirmed: the error for relay i if its command was not confirmed in ConfirmWait, else "".
func (s *State) Unconfirmed(i int, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &s.relays[i]
	if !st.pending || now.Sub(st.sentAt) < ConfirmWait {
		return ""
	}
	st.pending = false
	st.autoFail = st.silent
	return fmt.Sprintf("E:R%d no answer from zigbee", i+1)
}

// relayShow: sh r<N> as donoff2: I:R1=ON / OFF / DISABLED; UNKNOWN before the device told its state.
// Caller holds mu.
func (s *State) relayShow(what string, now time.Time) (string, bool) {
	if len(what) != 2 || what[0] != 'r' || what[1] < '1' || what[1] > '9' {
		return "", false
	}
	i := int(what[1] - '1')
	tag := "I:R" + what[1:] + "="
	switch {
	case i >= len(s.dev.Relays):
		return tag + "DISABLED", true
	case !s.relays[i].known || s.lost(now):
		return tag + "UNKNOWN", true
	case s.relays[i].on:
		return tag + "ON", true
	}
	return tag + "OFF", true
}

// relayRound: out/relays/rN and the timers, as donoff2 publishAll: time_comm (on for) / time_down
// (off for) of the first relay only when there are one or two relays, of each (time_comm2...) when more.
// A relay whose state is not known yet is not published. Caller holds mu.
func (s *State) relayRound(now time.Time) []Msg {
	if s.lost(now) { // the last state is old news: say nothing rather than a wrong state
		return nil
	}
	var out []Msg
	for i, r := range s.dev.Relays {
		if s.relays[i].known {
			out = append(out, Msg{Sub: "out/relays/" + r.Name, Payload: b01(s.relays[i].on)})
		}
	}
	for i := range s.dev.Relays {
		if i > 0 && len(s.dev.Relays) <= 2 {
			break
		}
		st := s.relays[i]
		if !st.known {
			continue
		}
		n := ""
		if i > 0 {
			n = strconv.Itoa(i + 1)
		}
		if st.on {
			out = append(out, Msg{Sub: "out/time_comm" + n, Payload: hms(now.Sub(st.since))},
				Msg{Sub: "out/time_down" + n, Payload: "00:00:00"})
		} else {
			out = append(out, Msg{Sub: "out/time_comm" + n, Payload: "OFF"},
				Msg{Sub: "out/time_down" + n, Payload: hms(now.Sub(st.since))})
		}
	}
	return out
}

func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func b01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
