package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func thermDevice(t *testing.T) *Device {
	t.Helper()
	c, err := Parse("../../packaging/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	d := &c.Devices[2]
	if d.Thermostat == nil {
		t.Fatal("example device 2 is not the thermostat")
	}
	d.Stale = 1 << 30
	return d
}

func setOf(rs []Reply) map[string]any {
	m := map[string]any{}
	for _, r := range rs {
		for k, v := range r.Set {
			m[k] = v
		}
	}
	return m
}

func TestDevThermo(t *testing.T) {
	d := thermDevice(t)
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local)
	s := newState(d, "test", t0)
	store := filepath.Join(t.TempDir(), "therm.json")
	if err := s.LoadSchedule(store); err != nil {
		t.Fatal(err)
	}
	s.Feed([]byte(`{"local_temperature":23.6,"current_heating_setpoint":21,"running_state":"heat","linkquality":240}`), t0)
	if rs := s.Tick(t0); len(rs) != 0 {
		t.Fatalf("hotter=0 must leave the device alone: %+v", rs)
	}
	r0 := s.Round(t0)
	// the mode of the sensor not known yet: the temperature is temp_out (the first), temp_ext has none
	if m, _ := find(r0, "out/sensors/temp_out"); m.Payload != "23.60" {
		t.Errorf("temp_out = %q", m.Payload)
	}
	if m, ok := find(r0, "out/sensors/temp_ext"); ok {
		t.Errorf("temp_ext published: %q", m.Payload)
	}
	if strings.Contains(s.Meta(), `"temp_ext"`) || !strings.Contains(s.Meta(), `"temp_out"`) {
		t.Errorf("meta: %s", s.Meta())
	}
	if m, _ := find(r0, "out/relays/r1"); m.Payload != "1" {
		t.Errorf("r1 (the heater) = %q", m.Payload)
	}
	if r := s.Command("r10", t0); r.Set != nil || r.Info != "E:R1 is the heater of the thermostat, hotter=1 or termostat=0" {
		t.Errorf("r10: %+v", r)
	}
	if !strings.Contains(s.Meta(), `"thermostat":"device"`) {
		t.Error(s.Meta())
	}

	t1 := t0.Add(5 * time.Second)
	for in, want := range map[string]string{
		"cooler=1": "E:the thermostat of the device only heats", "tsensor=temp_remote": "E:no such sensor, tsensors=both,temp_ext,temp_out",
		"rsensor=napic/temp_out": "E:the thermostat of the device follows its own sensor", "sh tsensor": "tsensor=?", "tsensor=-": "E:no such sensor, tsensors=both,temp_ext,temp_out",
	} {
		t1 = t1.Add(2 * time.Second)
		if a := s.Command(in, t1).Info; a != want {
			t.Errorf("%s: %q", in, a)
		}
	}
	t1 = t1.Add(2 * time.Second)
	if r := s.Command("tsensor=temp_ext", t1); r.Info != "N:tsensor=temp_ext" || r.Set["sensor"] != "external" || len(r.Set) != 1 || !r.Meta {
		t.Fatalf("tsensor: %+v", r)
	}
	s.Feed([]byte(`{"sensor":"external","local_temperature":22}`), t1)
	if m := s.Meta(); !strings.Contains(m, `"temp_ext"`) || strings.Contains(m, `"temp_out"`) {
		t.Errorf("meta of external: %s", m)
	}
	r1 := s.Round(t1)
	if m, _ := find(r1, "out/sensors/temp_ext"); m.Payload != "22.00" {
		t.Errorf("external: temp_ext = %q", m.Payload)
	}
	if m, ok := find(r1, "out/sensors/temp_out"); ok {
		t.Errorf("external: temp_out published: %q", m.Payload)
	}
	if m, _ := find(r1, "out/sensors/therm_json"); strings.Contains(m.Payload, `"temp"`) || !strings.Contains(m.Payload, `"temp_ext"`) {
		t.Errorf("group: %q", m.Payload)
	}
	if _, ok := find(r1, "out/sensors/temp_out_json"); ok {
		t.Error("a temperature of another mode has a _json")
	}
	if a := s.Command("sh tsensor", t1).Info; a != "tsensor=temp_ext" {
		t.Errorf("sh tsensor: %q", a)
	}
	// hotter off: a choice made on the device itself becomes tsensor, but not a stale report right after
	// the bridge sent another one
	s.Feed([]byte(`{"sensor":"both"}`), t1.Add(time.Minute+time.Second))
	if a := s.Command("sh tsensor", t1.Add(time.Minute+3*time.Second)).Info; a != "tsensor=both" {
		t.Errorf("chosen on the device: %q", a)
	}
	t1 = t1.Add(time.Minute + 5*time.Second)
	s.Command("tsensor=temp_ext", t1)
	s.Feed([]byte(`{"sensor":"both","local_temperature":22}`), t1)
	if a := s.Command("sh tsensor", t1.Add(2*time.Second)).Info; a != "tsensor=temp_ext" {
		t.Errorf("a stale report changed tsensor: %q", a)
	}
	s.Feed([]byte(`{"sensor":"external","local_temperature":22}`), t1)
	if a := s.Command("sh tsensors", t1).Info; a != "tsensors=both,temp_ext,temp_out" {
		t.Errorf("sh tsensors: %q", a)
	}
	t1 = t1.Add(2 * time.Second)
	s.Command("ctempl=2230", t1) // 22.3 -> 22.5 (step 0.5)
	t1 = t1.Add(2 * time.Second)
	s.Command("tdelta=5", t1) // 0.5 C
	t1 = t1.Add(2 * time.Second)
	if a := s.Command("hotter=1", t1).Info; a != "N:hotter=1" {
		t.Fatalf("hotter=1: %q", a)
	}
	s.Synced = func() bool { return false } // no clock: ctempl
	rs := s.Tick(t1.Add(time.Second))
	got := setOf(rs)
	if got["system_mode"] != "heat" || got["preset"] != "manual" || got["current_heating_setpoint"] != 22.5 || got["deadzone_temperature"] != 0.5 {
		t.Fatalf("hotter=1 sends %v", got)
	}
	if rs[0].Log != "L:thermostat heat 22.5C, hotter" {
		t.Errorf("log %q", rs[0].Log)
	}
	if rs := s.Tick(t1.Add(2 * time.Second)); len(rs) != 0 {
		t.Errorf("sent again at once: %+v", rs)
	}
	// the device takes everything but the dead zone: only it goes again, after DevResend
	s.Feed([]byte(`{"system_mode":"heat","preset":"manual","current_heating_setpoint":22.5}`), t1.Add(3*time.Second))
	if got := setOf(s.Tick(t1.Add(DevResend + 2*time.Second))); len(got) != 1 || got["deadzone_temperature"] != 0.5 {
		t.Errorf("resend: %v", got)
	}
	s.Feed([]byte(`{"deadzone_temperature":0.5}`), t1.Add(DevResend+3*time.Second))
	t2 := t1.Add(DevResend + 4*time.Second)
	if rs := s.Tick(t2); len(rs) != 0 {
		t.Errorf("all taken, but %+v", rs)
	}
	if a := s.Command("sh tdevice", t2).Info; a != "tdevice=mode=heat,set=22.5,dz=0.5,preset=manual,sensor=external" {
		t.Errorf("sh tdevice: %q", a)
	}
	// set by hand on the panel of the device: the setpoint becomes all the levels (saved), the sensor of
	// tsensor is set back while hotter is on
	_, logs, _ := s.Feed([]byte(`{"current_heating_setpoint":25,"sensor":"internal"}`), t2.Add(time.Second))
	if len(logs) != 2 || logs[0].Payload != "L:thermostat set on the device: atempl=25" || logs[1].Sub != "out/meta" {
		t.Errorf("log of the device, meta of the sensor: %+v", logs)
	}
	if got := setOf(s.Tick(t2.Add(2 * time.Second))); len(got) != 1 || got["sensor"] != "external" {
		t.Errorf("after the setpoint on the device: %v", got)
	}
	if a := s.Command("sh tls", t2.Add(3*time.Second)).Info; a != "C=25,D=25,N=25 dT=5" {
		t.Errorf("levels: %q", a)
	}
	if b, _ := os.ReadFile(store); !strings.Contains(string(b), `"ctempl": 25`) {
		t.Errorf("not saved: %s", b)
	}
	// the dead zone by hand: tdelta
	_, logs, _ = s.Feed([]byte(`{"deadzone_temperature":1.5}`), t2.Add(4*time.Second))
	if len(logs) != 1 || logs[0].Payload != "L:thermostat set on the device: tdelta=15" || s.sched.Tdelta != 15 {
		t.Errorf("dead zone: %+v %d", logs, s.sched.Tdelta)
	}
	// a late report: the bridge sent 23, the device still tells 25 (the value before), then takes it
	t2 = t2.Add(6 * time.Second)
	s.Command("atempl=23", t2)
	if got := setOf(s.Tick(t2.Add(time.Second))); got["current_heating_setpoint"] != 23.0 {
		t.Fatalf("atempl=23: %v", got)
	}
	if _, logs, _ = s.Feed([]byte(`{"current_heating_setpoint":25}`), t2.Add(2*time.Second)); len(logs) != 0 || s.sched.Ctempl != 23 {
		t.Errorf("a late report taken for a change: %+v %d", logs, s.sched.Ctempl)
	}
	s.Feed([]byte(`{"current_heating_setpoint":23}`), t2.Add(3*time.Second))
	// day and night by cschm1, with the clock
	s.Synced = func() bool { return true }
	t3 := t2.Add(10 * time.Second)
	s.Command("dtempl=24", t3)
	s.Command("ntempl=18", t3.Add(2*time.Second))
	s.Command("cschm1=000000001111111111111100", t3.Add(4*time.Second)) // 8..21 day
	h := s.hour(t3.Add(5 * time.Second))
	want := 18.0
	if h >= 8 && h <= 21 {
		want = 24
	}
	if got := setOf(s.Tick(t3.Add(5 * time.Second))); got["current_heating_setpoint"] != want {
		t.Errorf("hour %d: %v, want %v", h, got, want)
	}
	// termostat=0: mode off once, nothing more after
	t4 := t3.Add(20 * time.Second)
	r := s.Command("termostat=0", t4)
	if r.Info != "N:termostat=0" || r.Set["system_mode"] != "off" || len(r.Set) != 1 || r.Log != "L:thermostat off, from publisher" {
		t.Fatalf("termostat=0: %+v", r)
	}
	if rs := s.Tick(t4.Add(time.Second)); len(rs) != 0 {
		t.Errorf("after termostat=0: %+v", rs)
	}
	// off by the button of the device: hotter=0, the bridge leaves it off
	s.Command("hotter=1", t4.Add(2*time.Second))
	s.Tick(t4.Add(2500 * time.Millisecond))
	s.Feed([]byte(`{"system_mode":"heat"}`), t4.Add(2600*time.Millisecond))
	if _, logs, _ := s.Feed([]byte(`{"system_mode":"off"}`), t4.Add(2700*time.Millisecond)); len(logs) != 1 || s.sched.Hotter != 0 {
		t.Errorf("off on the device: %+v hotter=%d", logs, s.sched.Hotter)
	}
	if rs := s.Tick(t4.Add(2800 * time.Millisecond)); len(rs) != 0 {
		t.Errorf("after off on the device: %+v", rs)
	}
	// on by the button again: hotter as before, the bridge leads it again
	_, logs, _ = s.Feed([]byte(`{"system_mode":"heat"}`), t4.Add(2900*time.Millisecond))
	if len(logs) != 1 || logs[0].Payload != "L:thermostat set on the device: hotter=1" || s.sched.Hotter != 1 {
		t.Errorf("on on the device: %+v hotter=%d", logs, s.sched.Hotter)
	}
	// lschm on relay 1 ends it, as with a relay
	s.Command("hotter=1", t4.Add(3*time.Second))
	s.sched.Lschm[0] = 2
	if rs := s.Tick(t4.Add(4 * time.Second)); len(rs) != 1 || rs[0].Info != "E:ignore hotter, lschm,aofs" || s.sched.Hotter != 0 {
		t.Errorf("lschm: %+v", rs)
	}
}

func TestDevThermoConfig(t *testing.T) {
	dir := t.TempDir()
	head := `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a",`
	ok := `"thermostat":{"mode":"system_mode","on":"heat","off":"off","setpoint":"sp","min":5,"max":35}`
	for name, body := range map[string]string{
		"relays":   ok + `,"relays":[{"name":"r1","property":"state"}]`,
		"relays2":  ok + `,"relays":[{"name":"r1","property":"running_state","read_only":true},{"name":"r2","property":"state"}]`,
		"nomode":   `"thermostat":{"on":"heat","off":"off","setpoint":"sp","min":5,"max":35}`,
		"range":    `"thermostat":{"mode":"m","on":"heat","off":"off","setpoint":"sp","min":35,"max":5}`,
		"deadzone": `"thermostat":{"mode":"m","on":"heat","off":"off","setpoint":"sp","min":5,"max":35,"deadzone":"dz"}`,
		"preset":   `"thermostat":{"mode":"m","on":"heat","off":"off","setpoint":"sp","min":5,"max":35,"preset":"p"}`,
	} {
		f := filepath.Join(dir, name+".json")
		os.WriteFile(f, []byte(head+body+`}]}`), 0o600)
		if _, err := Parse(f); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	f := filepath.Join(dir, "ok.json")
	os.WriteFile(f, []byte(head+ok+`}]}`), 0o600)
	if _, err := Parse(f); err != nil {
		t.Errorf("ok: %v", err)
	}
}

func TestProfile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "c.json")
	os.WriteFile(f, []byte(`{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},
 "profiles":{"x5h":{"type":"thermostat-zigbee","stale":120,"group":"therm_json",
   "sensors":[{"name":"temp_out","fields":["local_temperature"],"mult":100}],
   "relays":[{"name":"r1","property":"running_state","on":"heat","off":"idle","read_only":true}],
   "thermostat":{"mode":"system_mode","on":"heat","off":"off","setpoint":"sp","min":5,"max":60,
     "deadzone":"dz","deadzone_min":0.5,"deadzone_max":9.5,"deadzone_step":0.5}}},
 "devices":[{"z2m":"x1","user":"donoff","dev_id":"a","profile":"x5h","sensors":[{"name":"zb_lqi","fields":["linkquality"]}]},
  {"z2m":"x2","user":"donoff","dev_id":"b","profile":"x5h","stale":60}]}`), 0o600)
	c, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	a, b := &c.Devices[0], &c.Devices[1]
	if a.Type != "thermostat-zigbee" || a.Stale != 120 || b.Stale != 60 || a.Group != "therm_json" {
		t.Errorf("%+v", a)
	}
	if len(a.Sensors) != 2 || a.Sensors[1].Name != "zb_lqi" || len(b.Sensors) != 1 || len(b.Relays) != 1 {
		t.Errorf("sensors %+v / %+v", a.Sensors, b.Sensors)
	}
	if a.Thermostat == b.Thermostat || a.Thermostat.Max != 60 {
		t.Error("thermostat not copied")
	}
	now := time.Now()
	s := NewState(b, "t", now)
	s.Command("tdelta=1.2", now)
	if dz := s.devDeadzone(); dz != 1 {
		t.Errorf("deadzone %v, want 1 (step 0.5)", dz)
	}
	os.WriteFile(f, []byte(`{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},
 "devices":[{"z2m":"x1","user":"donoff","dev_id":"a","profile":"nope"}]}`), 0o600)
	if _, err := Parse(f); err == nil {
		t.Error("no error for an unknown profile")
	}
}

// A device with "cool" (the lab240 board): cooler=1 sends mode cool with the day/night level, cooling
// shows on r1 ("heat|cool"), cooler=0 mode off; levels up to 150 C.
func TestDevThermoCool(t *testing.T) {
	d := thermDevice(t)
	d.Thermostat.Cool = "cool"
	d.Thermostat.Max = 150
	d.Relays[0].On = "heat|cool"
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local)
	s := newState(d, "test", t0)
	if err := s.LoadSchedule(filepath.Join(t.TempDir(), "cool.json")); err != nil {
		t.Fatal(err)
	}
	s.Feed([]byte(`{"local_temperature":80,"system_mode":"off","running_state":"idle"}`), t0)
	t1 := t0.Add(5 * time.Second)
	// a level from 100 up is in hundredths, as donoff2: 120 C is 12000
	if a := s.Command("atempl=12000", t1).Info; !strings.HasPrefix(a, "N:") {
		t.Fatalf("atempl=12000: %q", a)
	}
	t1 = t1.Add(2 * time.Second)
	if a := s.Command("cooler=1", t1).Info; a != "N:cooler=1" {
		t.Fatalf("cooler=1: %q", a)
	}
	m := setOf(s.Tick(t1))
	if m["system_mode"] != "cool" || m["current_heating_setpoint"] != 120.0 {
		t.Fatalf("cooling: %v", m)
	}
	s.Feed([]byte(`{"system_mode":"cool","running_state":"cool","current_heating_setpoint":120}`), t1)
	if m, _ := find(s.Round(t1), "out/relays/r1"); m.Payload != "1" {
		t.Errorf("r1 while cooling = %q", m.Payload)
	}
	t1 = t1.Add(2 * time.Second)
	if r := s.Command("cooler=0", t1); r.Set["system_mode"] != "off" {
		t.Errorf("cooler=0: %+v", r)
	}
}
