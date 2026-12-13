package bridge

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newState with the clock taken as synced, so the tests do not depend on the machine.
func newState(d *Device, fw string, now time.Time) *State {
	s := NewState(d, fw, now)
	s.Synced = func() bool { return true }
	return s
}

func jsyDevice(t *testing.T) *Device {
	t.Helper()
	c, err := Parse("../../packaging/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	return &c.Devices[0]
}

func find(ms []Msg, sub string) (Msg, bool) {
	for _, m := range ms {
		if m.Sub == sub {
			return m, true
		}
	}
	return Msg{}, false
}

func TestFormat(t *testing.T) {
	for _, c := range []struct {
		raw, mult int64
		want      string
	}{{23012, 100, "230.12"}, {5, 1000, "0.005"}, {-127, 1, "-127"}, {-12700, 100, "-127.00"}, {-5, 100, "-0.05"}, {7, 1, "7"}} {
		if g := format(c.raw, c.mult); g != c.want {
			t.Errorf("format(%d,%d) = %q, want %q", c.raw, c.mult, g, c.want)
		}
	}
}

func TestRoundJSY(t *testing.T) {
	d := jsyDevice(t)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) // 15:00 on the clock of the device (tz 3)
	s := newState(d, "test", t0)
	// 230.12 V, 1.234 A, 345.6 W, energy 32000/3200 = 10 kWh, pf 0.950, 50.01 Hz
	n, _, err := s.Feed([]byte(`{"l1":1,"linkquality":200,"val1_l1":23012,"val2_l1":1234,"val3_l1":3456,"val4_l1":0,"val5_l1":32000,"val6_l1":950,"val7_l1":5001,"val8_l1":25,"val9_l1":4099}`), t0)
	if err != nil || n != len(d.Sensors) {
		t.Fatalf("feed: %d %v", n, err)
	}
	r := s.Round(t0.Add(time.Second))
	for sub, want := range map[string]string{
		"out/sensors/jsy_voltage": "230.12", "out/sensors/jsy_current": "1.234", "out/sensors/jsy_power": "345.6",
		"out/sensors/jsy_energy": "10.000", "out/sensors/jsy_pf": "0.950", "out/sensors/jsy_freq": "50.01",
		"out/sensors/zb_lqi": "200", "out/time_up": "00:00:01",
	} {
		if m, ok := find(r, sub); !ok || m.Payload != want {
			t.Errorf("%s = %q, want %q", sub, m.Payload, want)
		}
	}
	j, _ := find(r, "out/sensors/jsy_voltage_json")
	if !strings.Contains(j.Payload, `"val":"23012","mult":100`) || !strings.Contains(j.Payload, `"timestamp":"2026-12-01T15:00:01Z"`) {
		t.Errorf("voltage json %s", j.Payload)
	}
	g, _ := find(r, "out/sensors/jsy_json")
	if !strings.Contains(g.Payload, `"voltage":"230.12"`) || !strings.Contains(g.Payload, `"energy":"10.000"`) {
		t.Errorf("group %s", g.Payload)
	}
	// energy high word: (65536 + 32000) / 3200 = 30.48 kWh
	s.Feed([]byte(`{"val4_l1":1,"val5_l1":32000}`), t0)
	if a := s.Command("sh jsy_energy", t0).Info; a != "jsy_energy=30.480" {
		t.Errorf("sh energy %q", a)
	}
}

func TestStale(t *testing.T) {
	d := jsyDevice(t)
	t0 := time.Now()
	s := newState(d, "test", t0)
	r := s.Round(t0)
	if m, _ := find(r, "out/sensors/jsy_voltage"); m.Payload != "-127.00" {
		t.Errorf("no data yet: %q", m.Payload)
	}
	if _, ok := find(r, "out/sensors/jsy_voltage_json"); ok {
		t.Error("_json without data")
	}
	s.Feed([]byte(`{"val1_l1":23000}`), t0)
	if m, _ := find(s.Round(t0), "out/sensors/jsy_voltage"); m.Payload != "230.00" {
		t.Errorf("fresh: %q", m.Payload)
	}
	late := t0.Add(time.Duration(d.Stale+1) * time.Second)
	if a := s.Command("sh age", late.Add(-time.Second)).Info; a != "age="+strconv.Itoa(d.Stale) {
		t.Errorf("age %q", a)
	}
	if r := s.Round(late); len(r) != 1 || r[0].Sub != "out/status" || r[0].Payload != "offline" {
		t.Errorf("stale: the device is lost, only out/status: %v", r)
	}
}

func TestCommands(t *testing.T) {
	s := newState(jsyDevice(t), "z2m-donoff 1", time.Now())
	t0 := time.Date(2026, 12, 1, 6, 5, 0, 0, time.UTC) // 9:05 on the clock of the device (tz 3)
	for in, want := range map[string]string{
		"sh time": "I:S=1,T=9:5:2026", "sh nosuch": "E: sh param not recognized", "sh ver": "ver=z2m-donoff 1",
		"  ": "", "sh devtype": "devtype=jsy-zigbee",
	} {
		if a := s.Command(in, t0).Info; a != want {
			t.Errorf("%q -> %q, want %q", in, a, want)
		}
	}
	if a := s.Command("kp=20;", t0).Info; a != "E:params error" {
		t.Errorf("set: %q", a)
	}
	if a := s.Command("r11", t0.Add(500*time.Millisecond)).Info; a != "DDOS CHECK" {
		t.Errorf("flood: %q", a)
	}
	if a := s.Command("sh time", t0.Add(600*time.Millisecond)).Info; !strings.HasPrefix(a, "I:S=1") {
		t.Errorf("a question is not flood-checked: %q", a)
	}
	if a := s.Command("r11", t0.Add(2*time.Second)).Info; a != "I:R1=DISABLED" {
		t.Errorf("relay of a device without relays: %q", a)
	}
}

func TestMeta(t *testing.T) {
	m := newState(jsyDevice(t), "fw1", time.Now()).Meta()
	if !strings.HasPrefix(m, `{"type":"jsy-zigbee","link":"zigbee","fw":"fw1","relays":0,"sensors":[{"name":"jsy_voltage","unit":"V","mult":100,"reg":72}`) {
		t.Error(m)
	}
}

func TestConfigChecks(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"nodev":   `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[]}`,
		"badid":   `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a/b","sensors":[{"name":"s","fields":["v"]}]}]}`,
		"wild":    `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"#","user":"donoff","dev_id":"a","sensors":[{"name":"s","fields":["v"]}]}]}`,
		"3fields": `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a","sensors":[{"name":"s","fields":["a","b","c"]}]}]}`,
		"unknown": `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"oops":1,"devices":[{"z2m":"x","user":"donoff","dev_id":"a","sensors":[{"name":"s","fields":["v"]}]}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Parse(p); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestUnsyncedClock(t *testing.T) {
	d := jsyDevice(t)
	t0 := time.Date(2026, 12, 1, 6, 5, 0, 0, time.UTC) // 9:05 on the clock of the device (tz 3)
	s := newState(d, "test", t0)
	s.Synced = func() bool { return false }
	s.Feed([]byte(`{"val1_l1":23000}`), t0)
	if a := s.Command("sh time", t0).Info; a != "I:S=0,T=9:5:2026" {
		t.Errorf("sh time: %q", a)
	}
	r := s.Round(t0)
	if m, _ := find(r, "out/sensors/jsy_voltage"); m.Payload != "230.00" {
		t.Errorf("the plain value goes without a clock: %q", m.Payload)
	}
	for _, sub := range []string{"out/sensors/jsy_voltage_json", "out/sensors/jsy_json"} {
		if _, ok := find(r, sub); ok {
			t.Errorf("%s published with an unsynced clock", sub)
		}
	}
}

func plugDevice(t *testing.T) *Device {
	t.Helper()
	c, err := Parse("../../packaging/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	d := &c.Devices[1]
	d.Stale = 1 << 30 // the clock tests jump hours ahead without a message; TestLost checks the real stale
	return d
}

func TestPlugRelay(t *testing.T) {
	d := plugDevice(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)
	s := newState(d, "test", t0)
	if a := s.Command("sh r1", t0).Info; a != "I:R1=UNKNOWN" {
		t.Errorf("before any message: %q", a)
	}
	if g := s.GetRequest(); len(g) != 1 || g["state"] != "" {
		t.Errorf("get: %v", g)
	}
	r := s.Round(t0)
	if _, ok := find(r, "out/relays/r1"); ok {
		t.Error("an unknown relay is published")
	}
	_, ch, err := s.Feed([]byte(`{"state":"ON","power":12.5,"voltage":208,"current":0.06,"energy":1.23,"linkquality":180}`), t0)
	if err != nil || len(ch) != 1 || ch[0].Sub != "out/relays/r1" || ch[0].Payload != "1" {
		t.Fatalf("first state: %v %v", ch, err)
	}
	if _, ch, _ = s.Feed([]byte(`{"state":"ON","power":13}`), t0.Add(time.Second)); len(ch) != 0 {
		t.Errorf("no change, but %v", ch)
	}
	r = s.Round(t0.Add(65 * time.Second))
	for sub, want := range map[string]string{
		"out/relays/r1": "1", "out/time_comm": "00:01:05", "out/time_down": "00:00:00",
		"out/sensors/plug_power": "13.00", "out/sensors/plug_voltage": "208.00", "out/sensors/plug_current": "0.06",
		"out/sensors/plug_energy": "1.23",
	} {
		if m, ok := find(r, sub); !ok || m.Payload != want {
			t.Errorf("%s = %q, want %q", sub, m.Payload, want)
		}
	}
	if !strings.Contains(s.Meta(), `"relays":1`) {
		t.Error(s.Meta())
	}

	// r10: a /set, no answer; confirmed by the next state
	t1 := t0.Add(100 * time.Second)
	rep := s.Command("r10", t1)
	if rep.Info != "" || rep.Set["state"] != "OFF" || rep.Relay != 0 {
		t.Fatalf("r10: %+v", rep)
	}
	_, ch, _ = s.Feed([]byte(`{"state":"OFF"}`), t1.Add(time.Second))
	if len(ch) != 3 || ch[0] != (Msg{Sub: "out/relays/r1", Payload: "0"}) || ch[1] != (Msg{Sub: "out/log", Payload: "L:r1:OFF, from publisher"}) ||
		ch[2] != (Msg{Sub: "out/info", Payload: "I:R1=OFF"}) {
		t.Errorf("off: %v", ch)
	}
	if _, ch, _ = s.Feed([]byte(`{"state":"OFF"}`), t1.Add(2*time.Second)); len(ch) != 0 {
		t.Errorf("confirmed once only: %v", ch)
	}
	if e := s.Unconfirmed(0, t1.Add(ConfirmWait)); e != "" {
		t.Errorf("confirmed, but %q", e)
	}
	if a := s.Command("sh r1", t1.Add(2*time.Second)).Info; a != "I:R1=OFF" {
		t.Errorf("sh r1: %q", a)
	}
	r = s.Round(t1.Add(31 * time.Second))
	if m, _ := find(r, "out/time_comm"); m.Payload != "OFF" {
		t.Errorf("time_comm %q", m.Payload)
	}
	if m, _ := find(r, "out/time_down"); m.Payload != "00:00:30" {
		t.Errorf("time_down %q", m.Payload)
	}

	// r11 with no answer from the device
	t2 := t1.Add(200 * time.Second)
	if rep = s.Command("r11", t2); rep.Set["state"] != "ON" {
		t.Fatalf("r11: %+v", rep)
	}
	if e := s.Unconfirmed(0, t2.Add(time.Second)); e != "" {
		t.Errorf("too early: %q", e)
	}
	if e := s.Unconfirmed(0, t2.Add(ConfirmWait)); e != "E:R1 no answer from zigbee" {
		t.Errorf("no answer: %q", e)
	}
	if a := s.Command("r21", t2.Add(3*time.Second)).Info; a != "I:R2=DISABLED" {
		t.Errorf("r21: %q", a)
	}
	if a := s.Command("sh r2", t2).Info; a != "I:R2=DISABLED" {
		t.Errorf("sh r2: %q", a)
	}
}

func TestRelayConfigChecks(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"name":  `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a","relays":[{"name":"r2","property":"state"}]}]}`,
		"prop":  `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a","relays":[{"name":"r1"}]}]}`,
		"poll":  `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a","poll":1,"relays":[{"name":"r1","property":"state"}]}]}`,
		"empty": `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a"}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Parse(p); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRelayAlreadyInState(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)
	s := newState(plugDevice(t), "test", t0)
	s.Feed([]byte(`{"state":"ON"}`), t0)
	s.Command("r11", t0.Add(time.Second))
	// zigbee2mqtt answers a /set with the state even when nothing changes: the command is confirmed
	_, ch, _ := s.Feed([]byte(`{"state":"ON"}`), t0.Add(2*time.Second))
	if len(ch) != 1 || ch[0] != (Msg{Sub: "out/info", Payload: "I:R1=ON"}) {
		t.Errorf("%v", ch)
	}
}

// plugAt: a plug with a known state at t (UTC), clock synced, tz 0 so the hour is the UTC hour.
func plugAt(t *testing.T, on bool, at time.Time) *State {
	s := newState(plugDevice(t), "test", at)
	s.sched.TZ = 0
	st := "OFF"
	if on {
		st = "ON"
	}
	s.Feed([]byte(`{"state":"`+st+`"}`), at)
	return s
}

// confirm feeds the state a Reply asked for, as the device would.
func confirm(s *State, r Reply, at time.Time) []Msg {
	_, ch, _ := s.Feed([]byte(`{"state":"`+r.Set["state"].(string)+`"}`), at)
	return ch
}

func TestScheduleSettings(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	s := plugAt(t, false, t0)
	at := t0
	cmd := func(in string) Reply { at = at.Add(2 * time.Second); return s.Command(in, at) }
	for _, c := range []struct{ in, want string }{
		{"lschm=5", "N:lschm=5"}, {"schm1=7", "N:schm1=7"}, {"lschm=21", "E:params error"}, {"lschm=99", "N:lschm=99"},
		{"aofs=30", "N:aofs=30"}, {"aofs=1201", "E:params error"}, {"aofs=x", "E:not set, INT wait"},
		{"nosync1=2", "E:params error"}, {"nosync1=y", "E:not set, 01 wait"}, {"tz=5", "N:tz=5"},
		{"cschm1=0", "N:CCSCM1=0"}, {"cschm1=7:1", "N:V[7]=1"}, {"cschm1=24:1", "E:params error"},
		{"om2=101", "E:Var error"}, {"om2=000000000000000000000011", "N:ONOFFMATRIX saved"}, {"kp=20", "E:params error"},
		{"resethour1", "I: R1 lschm last hour is reseted"}, {"resethour2", "I:R2=DISABLED"},
	} {
		if a := cmd(c.in).Info; a != c.want {
			t.Errorf("%s -> %q, want %q", c.in, a, c.want)
		}
	}
	for q, want := range map[string]string{
		"sh lschm": "lschm=99", "sh schm1": "schm1=99", "sh aofs": "aofs=30", "sh schma": "schma=99:30", "sh tz": "tz=5",
		"sh cschm1": "0000 0001 0000 0000 0000 0000", "sh cschm2": "0000 0000 0000 0000 0000 0011", "sh nosync1": "nosync1=0",
	} {
		if a := s.Command(q, at).Info; a != want {
			t.Errorf("%s -> %q, want %q", q, a, want)
		}
	}
}

func TestScheduleSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "donoff_plugzb1.json")
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	s := plugAt(t, false, t0)
	if err := s.LoadSchedule(path); err != nil {
		t.Fatal(err)
	}
	s.Command("lschm=5", t0)
	if _, err := os.Stat(path); err == nil {
		t.Fatal("saved without ; or save")
	}
	s.Command("aofs=20;", t0.Add(2*time.Second))
	s2 := plugAt(t, false, t0)
	if err := s2.LoadSchedule(path); err != nil {
		t.Fatal(err)
	}
	if a := s2.Command("sh schma", t0).Info; a != "schma=5:20" {
		t.Errorf("after ; %q", a)
	}
	s.Command("tz=4", t0.Add(4*time.Second))
	s.Command("save", t0.Add(6*time.Second))
	s3 := plugAt(t, false, t0)
	s3.LoadSchedule(path)
	if a := s3.Command("sh tz", t0).Info; a != "tz=4" {
		t.Errorf("after save %q", a)
	}
}

func TestScheduleRuns(t *testing.T) {
	// scheme 5 = hours 7..22
	t0 := time.Date(2026, 12, 3, 6, 59, 0, 0, time.UTC)
	s := plugAt(t, false, t0)
	s.Command("lschm=5", t0)
	if a := s.Tick(t0); len(a) != 0 {
		t.Fatalf("hour 6 is off: %v", a)
	}
	t1 := t0.Add(time.Minute) // 07:00
	a := s.Tick(t1)
	if len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Fatalf("07:00 on: %v", a)
	}
	if len(s.Tick(t1.Add(time.Second))) != 0 {
		t.Error("a second command while the first waits")
	}
	ch := confirm(s, a[0], t1.Add(time.Second))
	if len(ch) != 2 || ch[1] != (Msg{Sub: "out/log", Payload: "L:r1:ON, lschm,on"}) {
		t.Errorf("own command: log, no info answer: %v", ch)
	}
	// manual off inside an "on" hour without aofs: the schedule turns it back on
	r := s.Command("r10", t1.Add(10*time.Second))
	confirm(s, r, t1.Add(11*time.Second))
	if a = s.Tick(t1.Add(12 * time.Second)); len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Errorf("back on: %v", a)
	}
	confirm(s, a[0], t1.Add(13*time.Second))
	// 23:00 is off
	t2 := time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC)
	if a = s.Tick(t2); len(a) != 1 || a[0].Set["state"] != "OFF" {
		t.Errorf("23:00 off: %v", a)
	}
}

func TestScheduleAofs(t *testing.T) {
	// lschm=2 (always) + aofs=30: on once at the start of every hour, off after 30 s, not again that hour
	t0 := time.Date(2026, 12, 3, 9, 0, 5, 0, time.UTC)
	s := plugAt(t, false, t0)
	s.Command("lschm=2", t0)
	s.Command("aofs=30", t0.Add(2*time.Second))
	a := s.Tick(t0.Add(3 * time.Second))
	if len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Fatalf("on: %v", a)
	}
	confirm(s, a[0], t0.Add(4*time.Second))
	if a = s.Tick(t0.Add(20 * time.Second)); len(a) != 0 {
		t.Errorf("too early: %v", a)
	}
	a = s.Tick(t0.Add(35 * time.Second))
	if len(a) != 1 || a[0].Set["state"] != "OFF" {
		t.Fatalf("aofs off: %v", a)
	}
	ch := confirm(s, a[0], t0.Add(36*time.Second))
	if ch[1].Payload != "L:r1:OFF, aofs,off" {
		t.Errorf("%v", ch)
	}
	if a = s.Tick(t0.Add(10 * time.Minute)); len(a) != 0 {
		t.Errorf("again in the same hour: %v", a)
	}
	if a = s.Tick(time.Date(2026, 12, 3, 10, 0, 1, 0, time.UTC)); len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Errorf("next hour: %v", a)
	}
}

func TestScheduleNoClock(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := plugAt(t, true, t0)
	s.Synced = func() bool { return false }
	s.Command("lschm=5", t0)
	if a := s.Tick(t0); len(a) != 1 || a[0].Set["state"] != "OFF" {
		t.Errorf("nosync1=0 -> off: %v", a)
	}
	s2 := plugAt(t, false, t0)
	s2.Synced = func() bool { return false }
	s2.Command("lschm=5", t0)
	s2.Command("nosync1=1", t0.Add(2*time.Second))
	if a := s2.Tick(t0); len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Errorf("nosync1=1 -> on: %v", a)
	}
}

func TestScheduleZeroTurnsOff(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := plugAt(t, true, t0)
	r := s.Command("lschm=0", t0)
	if r.Info != "N:lschm=0" || r.Set["state"] != "OFF" {
		t.Errorf("%+v", r)
	}
}

func TestScheduleTZ(t *testing.T) {
	// 04:00 UTC is 07:00 at tz=3 (the default): scheme 5 is on
	t0 := time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)
	s := newState(plugDevice(t), "test", t0)
	s.Feed([]byte(`{"state":"OFF"}`), t0)
	s.Command("lschm=5", t0)
	if a := s.Tick(t0); len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Errorf("%v", a)
	}
}

func TestScheduleBackoff(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := plugAt(t, false, t0)
	s.Command("lschm=2", t0)
	if a := s.Tick(t0); len(a) != 1 {
		t.Fatal(a)
	}
	if e := s.Unconfirmed(0, t0.Add(ConfirmWait)); e == "" {
		t.Fatal("no error")
	}
	if a := s.Tick(t0.Add(ConfirmWait + time.Second)); len(a) != 0 {
		t.Errorf("retried at once: %v", a)
	}
	if a := s.Tick(t0.Add(ConfirmWait*6 + time.Second)); len(a) != 1 {
		t.Errorf("no retry later: %v", a)
	}
}

func TestScheduleClockJump(t *testing.T) {
	// scheme 2 + aofs: the clock gets synced in the middle of an hour: not a new hour, no watering now
	t0 := time.Date(2026, 12, 3, 9, 20, 0, 0, time.UTC)
	s := plugAt(t, false, t0)
	synced := false
	s.Synced = func() bool { return synced }
	s.Command("lschm=2", t0)
	s.Command("aofs=30", t0.Add(2*time.Second))
	s.Tick(t0) // no clock: scheme 2 needs none, on
	s2 := plugAt(t, false, t0)
	s2.Synced = func() bool { return synced }
	s2.Command("aofs=30", t0)
	s2.Tick(t0) // no scheme yet: nothing
	s2.Command("lschm=2", t0.Add(2*time.Second))
	synced = true
	if a := s2.Tick(t0.Add(3 * time.Second)); len(a) != 0 {
		t.Errorf("clock jump is not a new hour: %v", a)
	}
}

// thermoPlug: the plug, relay known (off), clock synced, tz 0, temp_remote from napic/temp_out at t0.
func thermoPlug(t *testing.T, t0 time.Time, temp string) (*State, func(string) Reply) {
	s := plugAt(t, false, t0)
	at := t0
	cmd := func(in string) Reply { at = at.Add(2 * time.Second); return s.Command(in, at) }
	if a := cmd("rsensor=napic/temp_out").Info; a != "N:rsensor=napic/temp_out" {
		t.Fatal(a)
	}
	tp := s.RemoteTopics()
	if len(tp) != 2 || tp[0] != "/donoff/napic/out/sensors/temp_out" || tp[1] != "/donoff/napic/out/status" {
		t.Fatal(tp)
	}
	s.FeedRemote(tp[0], []byte(temp), t0)
	return s, cmd
}

func TestThermoSettings(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s, cmd := thermoPlug(t, t0, "22.88")
	for _, c := range []struct{ in, want string }{
		{"tsensor=temp_x", "E:no such sensor, tsensors=temp_remote"}, {"tsensor=rsensor", "N:tsensor=temp_remote"}, {"tsensor=temp_remote", "N:tsensor=temp_remote"},
		{"rsensor=plugzb1/x", "E:rsensor of itself"}, {"rsensor=a b", "E:params error, rsensor=dev/value"},
		{"atempl=21", "N:C=21,D=21,N=21 dT=10"}, {"tdelta=5", "N:tdelta=5"}, {"tmatrix=7:25", "N:V[7]=25"},
		{"tmatrix=x", "E:params error"}, {"termostat=1", "E:params error, only termostat=0"},
		{"hotter=1", "N:hotter=1"}, {"r11", "E: R1 by termostat, hotter=0 or cooler=0 first"},
		{"cooler=1", "N:cooler=1"},
	} {
		if a := cmd(c.in).Info; a != c.want {
			t.Errorf("%s -> %q, want %q", c.in, a, c.want)
		}
	}
	for q, want := range map[string]string{
		"sh hotter": "hotter=0", "sh cooler": "cooler=1", "sh termostat": "termostat=1", "sh tls": "C=21,D=21,N=21 dT=5",
		"sh tsensor": "tsensor=temp_remote", "sh tsensors": "tsensors=temp_remote", "sh temp_remote": "temp_remote=22.88",
		"sh rsensor": "rsensor=napic/temp_out, val=22.88, age=0s",
	} {
		if a := s.Command(q, t0).Info; a != want {
			t.Errorf("%s -> %q, want %q", q, a, want)
		}
	}
	if a := cmd("lschm=5").Info; a != "N:lschm=5" || s.thermostatOn() {
		t.Errorf("lschm ends the thermostat: %q %v", a, s.thermostatOn())
	}
	if a := cmd("rsensor=-").Info; a != "N:rsensor=-" || s.RemoteTopics() != nil {
		t.Error(a)
	}
	if a := s.Command("sh tsensor", t0).Info; a != "tsensor=temp_remote (no such sensor)" {
		t.Error(a)
	}
}

func TestThermoHotter(t *testing.T) {
	// hotter=1 at 12:00: day by cschm1 (10..21) -> dtempl=22, delta 1 C
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s, cmd := thermoPlug(t, t0, "21.50")
	cmd("tsensor=temp_remote")
	cmd("dtempl=22")
	cmd("ntempl=16")
	cmd("hotter=1")
	tp := s.RemoteTopics()[0]
	a := s.Tick(t0.Add(10 * time.Second))
	if len(a) != 2 || a[0].Log != "N:temp_remote ok from napic/temp_out" || a[1].Set["state"] != "ON" {
		t.Fatalf("21.5 < 22: on, %+v", a)
	}
	ch := confirm(s, a[1], t0.Add(11*time.Second))
	if ch[1].Payload != "L:r1:ON, hotter" {
		t.Error(ch)
	}
	s.FeedRemote(tp, []byte("22.50"), t0.Add(20*time.Second))
	if a = s.Tick(t0.Add(21 * time.Second)); len(a) != 0 {
		t.Errorf("22.5 inside the delta: %+v", a)
	}
	s.FeedRemote(tp, []byte("23.00"), t0.Add(30*time.Second))
	if a = s.Tick(t0.Add(31 * time.Second)); len(a) != 1 || a[0].Set["state"] != "OFF" {
		t.Fatalf("23 >= 22+1: off, %+v", a)
	}
	confirm(s, a[0], t0.Add(32*time.Second))
	// night (23:00) level 16: 23 C stays off; the source goes offline: off, logged once
	t1 := time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC)
	s.FeedRemote(tp, []byte("15.00"), t1)
	if a = s.Tick(t1); len(a) != 1 || a[0].Set["state"] != "ON" {
		t.Fatalf("night 15 < 16: on, %+v", a)
	}
	confirm(s, a[0], t1.Add(time.Second))
	s.FeedRemote(s.RemoteTopics()[1], []byte("offline"), t1.Add(2*time.Second))
	a = s.Tick(t1.Add(3 * time.Second))
	if len(a) != 2 || a[0].Log != "E:temp_remote source offline napic/temp_out" || a[1].Set["state"] != "OFF" {
		t.Fatalf("offline: %+v", a)
	}
	confirm(s, a[1], t1.Add(4*time.Second))
	if a = s.Tick(t1.Add(5 * time.Second)); len(a) != 0 {
		t.Errorf("logged once: %+v", a)
	}
	if a := s.Command("sh temp_remote", t1).Info; a != "temp_remote=-127.00" {
		t.Error(a)
	}
}

func TestThermoStaleAndMatrix(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
	s, cmd := thermoPlug(t, t0, "24.00")
	cmd("tsensor=temp_remote")
	cmd("tmatrix=7:25")
	cmd("hotter=2")
	if a := s.Tick(t0.Add(10 * time.Second)); len(a) != 2 || a[1].Set["state"] != "ON" {
		t.Fatalf("24 < tmatrix[7]=25: %+v", a)
	}
	s2, cmd2 := thermoPlug(t, t0, "-127")
	cmd2("tsensor=temp_remote")
	cmd2("cooler=1")
	s2.Feed([]byte(`{"state":"ON"}`), t0)
	if a := s2.Tick(t0.Add(10 * time.Second)); len(a) != 2 || a[0].Log != "E:temp_remote source error napic/temp_out" || a[1].Set["state"] != "OFF" {
		t.Fatalf("source error: %+v", a)
	}
	s3, cmd3 := thermoPlug(t, t0, "30")
	cmd3("tsensor=temp_remote")
	cmd3("cooler=1")
	if a := s3.Tick(t0.Add(10 * time.Second)); len(a) != 2 || a[1].Set["state"] != "ON" {
		t.Fatalf("cooler 30 > 20: %+v", a)
	}
	if a := s3.Tick(t0.Add(200 * time.Second)); len(a) == 0 || a[0].Log != "E:temp_remote no data napic/temp_out" {
		t.Fatalf("stale after rtimeout 120: %+v", a)
	}
}

func TestThermoSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s, cmd := thermoPlug(t, t0, "20")
	s.LoadSchedule(path)
	cmd("tsensor=temp_remote")
	cmd("hotter=1")
	if a := cmd("save").Info; a != "N: saved" {
		t.Errorf("save: %q", a)
	}
	s2 := plugAt(t, false, t0)
	s2.LoadSchedule(path)
	if a := s2.Command("sh rsensor", t0).Info; a != "rsensor=napic/temp_out, no data yet" {
		t.Error(a)
	}
	if a := s2.Command("sh termostat", t0).Info; a != "termostat=1" {
		t.Error(a)
	}
}

func TestLost(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	d := plugDevice(t)
	d.Stale = 120
	s := newState(d, "test", t0)
	if s.Status(t0) != "online" {
		t.Error("before the first message the device is unknown, not lost")
	}
	if s2 := newState(d, "test", t0); s2.Status(t0.Add(121*time.Second)) != "offline" {
		t.Error("never heard since the start for longer than stale: lost")
	}
	s.Feed([]byte(`{"state":"ON","power":17}`), t0)
	m := s.Round(t0.Add(time.Second))
	if !hasMsg(m, "out/status", "online") || !hasMsg(m, "out/relays/r1", "1") {
		t.Errorf("fresh: %v", m)
	}
	t1 := t0.Add(121 * time.Second)
	m = s.Round(t1)
	if len(m) != 1 || !hasMsg(m, "out/status", "offline") {
		t.Errorf("lost: %v", m)
	}
	if m = s.Round(t1.Add(10 * time.Second)); len(m) != 0 {
		t.Errorf("a lost device says nothing, out/status only on a change: %v", m)
	}
	for _, c := range []string{"sh r1", "sh plug_power", "r11", "lschm=1"} {
		if r := s.Command(c, t1); r.Info != "" || r.Set != nil {
			t.Errorf("%s to a lost device: %+v", c, r)
		}
	}
	if a := s.Tick(t1.Add(2 * time.Second)); len(a) != 0 {
		t.Errorf("no clock rule commands to a lost device: %v", a)
	}
	s.Feed([]byte(`{"state":"ON"}`), t1.Add(3*time.Second))
	if m = s.Round(t1.Add(4 * time.Second)); !hasMsg(m, "out/status", "online") || !hasMsg(m, "out/relays/r1", "1") {
		t.Errorf("back: %v", m)
	}
	// zigbee2mqtt availability: offline at once, whatever the time
	s.FeedAvailability([]byte(`{"state":"offline"}`))
	if !s.Lost(t1.Add(5*time.Second)) || s.Status(t1.Add(5*time.Second)) != "offline" {
		t.Error("availability offline")
	}
	s.FeedAvailability([]byte("online"))
	if s.Lost(t1.Add(5 * time.Second)) {
		t.Error("availability online (old bare form)")
	}
}

func hasSub(m []Msg, sub string) bool {
	for _, x := range m {
		if x.Sub == sub {
			return true
		}
	}
	return false
}

func hasMsg(m []Msg, sub, p string) bool {
	for _, x := range m {
		if x.Sub == sub && x.Payload == p {
			return true
		}
	}
	return false
}

func TestZ2MDown(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	d := plugDevice(t)
	s := newState(d, "test", t0)
	s.Feed([]byte(`{"state":"ON"}`), t0)
	s.Round(t0)
	if !BridgeState([]byte(`{"state":"offline"}`)) || BridgeState([]byte("online")) || BridgeState([]byte(`{"state":"online"}`)) {
		t.Error("BridgeState")
	}
	s.SetZ2MDown(true)
	if m := s.Round(t0.Add(time.Second)); len(m) != 1 || !hasMsg(m, "out/status", "offline") {
		t.Errorf("zigbee2mqtt down: %v", m)
	}
	s.SetZ2MDown(false)
	if m := s.Round(t0.Add(2 * time.Second)); !hasMsg(m, "out/status", "online") {
		t.Errorf("zigbee2mqtt back, the device heard within stale: %v", m)
	}
}
