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
	t0 := time.Date(2026, 12, 1, 15, 0, 0, 0, time.Local)
	s := newState(d, "test", t0)
	// 230.12 V, 1.234 A, 345.6 W, energy 32000/3200 = 10 kWh, pf 0.950, 50.01 Hz
	n, err := s.Feed([]byte(`{"l1":1,"linkquality":200,"val1_l1":23012,"val2_l1":1234,"val3_l1":3456,"val4_l1":0,"val5_l1":32000,"val6_l1":950,"val7_l1":5001,"val8_l1":25,"val9_l1":4099}`), t0)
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
	if a := s.Command("sh jsy_energy", t0); a != "jsy_energy=30.480" {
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
	if m, _ := find(s.Round(late), "out/sensors/jsy_voltage"); m.Payload != "-127.00" {
		t.Errorf("stale: %q", m.Payload)
	}
	if a := s.Command("sh age", late); a != "age="+strconv.Itoa(d.Stale+1) {
		t.Errorf("age %q", a)
	}
}

func TestCommands(t *testing.T) {
	s := newState(jsyDevice(t), "z2m-donoff 1", time.Now())
	t0 := time.Date(2026, 12, 1, 9, 5, 0, 0, time.Local)
	for in, want := range map[string]string{
		"sh time": "I:S=1,T=9:5:2026", "sh nosuch": "E: sh param not recognized", "sh ver": "ver=z2m-donoff 1",
		"  ": "", "sh devtype": "devtype=jsy-zigbee",
	} {
		if a := s.Command(in, t0); a != want {
			t.Errorf("%q -> %q, want %q", in, a, want)
		}
	}
	if a := s.Command("ctempl=20;", t0); a != "E:params error" {
		t.Errorf("set: %q", a)
	}
	if a := s.Command("r11", t0.Add(500*time.Millisecond)); a != "DDOS CHECK" {
		t.Errorf("flood: %q", a)
	}
	if a := s.Command("sh time", t0.Add(600*time.Millisecond)); !strings.HasPrefix(a, "I:S=1") {
		t.Errorf("a question is not flood-checked: %q", a)
	}
	if a := s.Command("r11", t0.Add(2*time.Second)); a != "no command" {
		t.Errorf("bare: %q", a)
	}
}

func TestMeta(t *testing.T) {
	m := newState(jsyDevice(t), "fw1", time.Now()).Meta()
	if !strings.HasPrefix(m, `{"type":"jsy-zigbee","fw":"fw1","relays":0,"sensors":[{"name":"jsy_voltage","unit":"V","mult":100,"reg":72}`) {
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
	t0 := time.Date(2026, 12, 1, 9, 5, 0, 0, time.Local)
	s := newState(d, "test", t0)
	s.Synced = func() bool { return false }
	s.Feed([]byte(`{"val1_l1":23000}`), t0)
	if a := s.Command("sh time", t0); a != "I:S=0,T=9:5:2026" {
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
