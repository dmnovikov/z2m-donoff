package bridge

// A device that went silent: no zigbee2mqtt message for Stale seconds, or zigbee2mqtt says it is offline
// (zigbee2mqtt/<device>/availability, when availability is on in zigbee2mqtt). Then the bridge does not
// pretend to know it: out/status = offline, relays UNKNOWN and not published, the clock rules wait.

import (
	"encoding/json"
	"strings"
	"time"
)

// LostPoll: how often to ask a lost device for its state (/get), instead of Device.Poll.
const LostPoll = 5 * time.Minute

// lost: the device is not heard for Stale seconds; one never heard since the bridge started counts from
// the start (a device that is off when the bridge starts is lost too, not online with -127). Caller holds mu.
func (s *State) lost(now time.Time) bool {
	if s.availOffline || s.z2mDown {
		return true
	}
	ref := s.last
	if ref.IsZero() {
		ref = s.started
	}
	return now.Sub(ref) > time.Duration(s.dev.Stale)*time.Second
}

// Lost is lost for the caller without the lock.
func (s *State) Lost(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lost(now)
}

// FeedAvailability takes zigbee2mqtt/<device>/availability: {"state":"online"} or the old bare "online".
func (s *State) FeedAvailability(p []byte) {
	state := strings.TrimSpace(string(p))
	var m struct {
		State string `json:"state"`
	}
	if json.Unmarshal(p, &m) == nil && m.State != "" {
		state = m.State
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.availOffline = state == "offline"
}

// SetZ2MDown: zigbee2mqtt is gone (bridge/state offline, or the connection to its broker is lost):
// every device is lost at once. Back up: each device is online again with its next message.
func (s *State) SetZ2MDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.z2mDown = down
}

// BridgeState reads zigbee2mqtt/bridge/state: {"state":"online"} or the old bare "online"; true = offline.
func BridgeState(p []byte) bool {
	state := strings.TrimSpace(string(p))
	var m struct {
		State string `json:"state"`
	}
	if json.Unmarshal(p, &m) == nil && m.State != "" {
		state = m.State
	}
	return state == "offline"
}

// Status is out/status as it should be now: offline while the device is lost.
func (s *State) Status(now time.Time) string {
	if s.Lost(now) {
		return "offline"
	}
	return "online"
}

// statusRound: out/status (retained) when it changed since the last one published. Caller holds mu.
func (s *State) statusRound(now time.Time) []Msg {
	st := "online"
	if s.lost(now) {
		st = "offline"
	}
	if st == s.statusSent {
		return nil
	}
	s.statusSent = st
	return []Msg{{Sub: "out/status", Payload: st, Retained: true}}
}

// StatusSent: run.go published this out/status itself (on connect).
func (s *State) StatusSent(st string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statusSent = st
}
