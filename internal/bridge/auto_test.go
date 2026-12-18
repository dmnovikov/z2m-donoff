package bridge

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const autoCfg = `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"state_dir":"%DIR%",
 "auto":{"user":"donoff"},
 "profiles":{"x5h":{"models":["X5H-GB-B"],"prefix":"thermzb","type":"thermostat-zigbee",
   "sensors":[{"name":"temp_out","fields":["local_temperature"],"mult":100},{"name":"zb_lqi","fields":["linkquality"]}],
   "relays":[{"name":"r1","property":"running_state","on":"heat","off":"idle","read_only":true}],
   "thermostat":{"mode":"system_mode","on":"heat","off":"off","setpoint":"sp","min":5,"max":60}}},
 "devices":[{"z2m":"0xa1","user":"donoff","dev_id":"thermzb1","profile":"x5h"},
  {"z2m":"0xa3","user":"donoff","dev_id":"thermzb3","profile":"x5h"}]}`

func zdev(ieee, name, model string) ZDevice {
	z := ZDevice{IEEE: ieee, Name: name, Type: "Router", Interview: true}
	z.Def = &ZDef{Model: model, Vendor: "Tuya"}
	return z
}

func TestAuto(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	os.WriteFile(p, []byte(strings.ReplaceAll(autoCfg, "%DIR%", dir)), 0o600)
	c, err := Parse(p)
	if err != nil {
		t.Fatal(err)
	}
	b := &runner{c: c, unknown: map[string]bool{}}
	for i := range c.Devices {
		b.devs = append(b.devs, &c.Devices[i])
	}
	pick := func(z ZDevice) *Device { d, _ := b.pick(z); return d }
	if d := pick(zdev("0xA1", "0xa1", "X5H-GB-B")); d != nil { // in devices (the address in another case)
		t.Errorf("a known device added: %+v", d)
	}
	if d := pick(zdev("0xb1", "0xb1", "TS011F")); d != nil {
		t.Errorf("no profile, added: %+v", d)
	}
	z := zdev("0xc1", "0xc1", "X5H-GB-B")
	z.Interview = false
	if d := pick(z); d != nil {
		t.Error("added before the interview")
	}
	z.Interview = true
	d := pick(z)
	if d == nil || d.DevID != "thermzb2" || d.User != "donoff" || d.Z2M != "0xc1" || d.Thermostat == nil || len(d.Relays) != 1 {
		t.Fatalf("added: %+v", d)
	}
	if d := pick(z); d != nil {
		t.Error("added twice")
	}
	if d := pick(zdev("0xc2", "0xc2", "X5H-GB-B")); d == nil || d.DevID != "thermzb4" { // thermzb3 is taken
		t.Errorf("the next: %+v", d)
	}
	if d := pick(zdev("0xc1", "kitchen", "X5H-GB-B")); d != nil { // renamed: the same device
		t.Errorf("renamed, added again: %+v", d)
	}
	l, err := LoadAuto(c)
	if err != nil || len(l) != 2 || fmt.Sprint(l[0]) != fmt.Sprint(AutoDev{IEEE: "0xc1", Z2M: "kitchen", DevID: "thermzb2", Profile: "x5h", Model: "X5H-GB-B",
		Names: map[string]string{"thermzb": "thermzb2"}}) || l[1].DevID != "thermzb4" {
		t.Fatalf("auto.json: %+v %v", l, err)
	}
	// after a restart: the same names
	c2, _ := Parse(p)
	d2, err := c2.AutoDevice(l[0])
	if err != nil || d2.DevID != "thermzb2" || d2.Z2M != "kitchen" {
		t.Errorf("again: %+v %v", d2, err)
	}
	if _, err := c2.AutoDevice(AutoDev{IEEE: "0xd", Z2M: "0xd", DevID: "thermzb1", Profile: "x5h"}); err == nil {
		t.Error("a taken dev_id accepted")
	}
}

func TestAutoConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	for name, body := range map[string]string{
		"noprefix": `"profiles":{"a":{"models":["M"]}},"auto":{"user":"donoff"},"devices":[]`,
		"nouser":   `"profiles":{"a":{"models":["M"],"prefix":"a"}},"auto":{},"devices":[]`,
	} {
		os.WriteFile(p, []byte(`{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},`+body+`}`), 0o600)
		if _, err := Parse(p); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	os.WriteFile(p, []byte(`{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},
 "profiles":{"a":{"models":["M"],"prefix":"a","sensors":[{"name":"x","fields":["x"]}]}},"auto":{"user":"donoff"},"devices":[]}`), 0o600)
	if _, err := Parse(p); err != nil {
		t.Errorf("auto with no devices: %v", err)
	}
}

const lab240Cfg = `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"state_dir":"%DIR%",
 "auto":{"user":"donoff"},
 "profiles":{"lab240":{"models":["donoff-zds1820","donoff-zntc4"],"prefixes":{"donoff-zds1820":"zds","donoff-zntc4":"zntc"},
   "reinterview":true,"group":"zsens_json",
   "exposes":[{"property":"temperature","name":"temp_out","key":"temp","mult":100,"unit":"C",
      "endpoints":{"10":"temp_out","11":"temp_out2","20":"ntc1","21":"ntc2"}},
    {"property":"pressure","name":"pressure","unit":"hPa"},
    {"property":"linkquality","name":"zb_lqi","key":"lqi"}]}},
 "devices":[]}`

func labdev(model string, exposes ...Expose) ZDevice {
	z := zdev("0xe1", "0xe1", model)
	z.Def.Vendor = "lab240"
	z.Def.Exposes = append(exposes, Expose{Property: "linkquality"}, Expose{Property: "identify"})
	return z
}

func names(d *Device) string {
	var l []string
	for _, s := range d.Sensors {
		l = append(l, s.Name+":"+strings.Join(s.Fields, ",")+":"+s.Key)
	}
	return strings.Join(l, " ")
}

func TestAutoExposes(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	os.WriteFile(p, []byte(strings.ReplaceAll(lab240Cfg, "%DIR%", dir)), 0o600)
	c, err := Parse(p)
	if err != nil {
		t.Fatal(err)
	}
	b := &runner{c: c, unknown: map[string]bool{}}
	z := labdev("donoff-zds1820", Expose{Property: "temperature"})
	d, old := b.pick(z)
	if d == nil || old != nil || d.DevID != "zds1" || names(d) != "temp_out:temperature:temp zb_lqi:linkquality:lqi" {
		t.Fatalf("added: %+v %v", d, old)
	}
	tg := &target{st: NewState(d, "t", time.Now()), topic: "zigbee2mqtt/0xe1"}
	b.ts = append(b.ts, tg)
	if d, old := b.pick(z); d != nil || old != nil {
		t.Fatalf("the same, made again: %+v", d)
	}
	// a second DS18B20: two endpoints, the same model and name
	z = labdev("donoff-zds1820", Expose{Property: "temperature_10", Endpoint: "10"},
		Expose{Property: "temperature_11", Endpoint: "11"}, Expose{Property: "temperature_12", Endpoint: "12"})
	d, old = b.pick(z)
	if d == nil || old != tg || d.DevID != "zds1" ||
		names(d) != "temp_out:temperature_10:temp temp_out2:temperature_11:temp_out2 temp_out_12:temperature_12:temp_out_12 zb_lqi:linkquality:lqi" {
		t.Fatalf("again: %+v %v", d, old)
	}
	b.remove(old)
	b.ts = append(b.ts, &target{st: NewState(d, "t", time.Now()), topic: "zigbee2mqtt/0xe1"})
	// an ADS1115 connected: another model, another prefix
	z = labdev("donoff-zntc4", Expose{Property: "temperature_10", Endpoint: "10"}, Expose{Property: "temperature_20", Endpoint: "20"},
		Expose{Property: "temperature_21", Endpoint: "21"})
	d, old = b.pick(z)
	if d == nil || old == nil || d.DevID != "zntc1" || names(d) != "temp_out:temperature_10:temp ntc1:temperature_20:ntc1 ntc2:temperature_21:ntc2 zb_lqi:linkquality:lqi" {
		t.Fatalf("other model: %+v %v", d, old)
	}
	l, _ := LoadAuto(c)
	if len(l) != 1 || l[0].DevID != "zntc1" || l[0].Model != "donoff-zntc4" || len(l[0].Exposes) != 4 {
		t.Fatalf("auto.json: %+v", l)
	}
	// after a restart: the sensors from auto.json
	c2, _ := Parse(p)
	d2, err := c2.AutoDevice(l[0])
	if err != nil || names(d2) != names(d) {
		t.Errorf("restart: %v %v", names(d2), err)
	}
	// a model of no profile: stays
	if d, old := b.pick(labdev("donoff-zjsy1")); d != nil || old != nil {
		t.Errorf("no profile, made again: %+v", d)
	}
	// back to a DS18B20 only: its name of then, zds1, not a new one
	b.remove(old)
	tg = &target{st: NewState(d, "t", time.Now()), topic: "zigbee2mqtt/0xe1"}
	b.ts = append(b.ts, tg)
	d, old = b.pick(labdev("donoff-zds1820", Expose{Property: "temperature"}))
	if d == nil || old != tg || d.DevID != "zds1" {
		t.Fatalf("back to zds: %+v %v", d, old)
	}
	b.remove(old)
	b.ts = append(b.ts, &target{st: NewState(d, "t", time.Now()), topic: "zigbee2mqtt/0xe1"})
	// another board with NTCs: zntc1 stays the first one's
	z2 := labdev("donoff-zntc4", Expose{Property: "temperature_20", Endpoint: "20"})
	z2.IEEE, z2.Name = "0xe2", "0xe2"
	if d2, _ := b.pick(z2); d2 == nil || d2.DevID != "zntc2" {
		t.Fatalf("another board: %+v", d2)
	}
	// and the first one with NTCs again: zntc1
	d, old = b.pick(z)
	if d == nil || old == nil || d.DevID != "zntc1" {
		t.Fatalf("back to zntc: %+v %v", d, old)
	}
	l, _ = LoadAuto(c)
	if fmt.Sprint(l[0].Names) != "map[zds:zds1 zntc:zntc1]" {
		t.Errorf("names: %v", l[0].Names)
	}
}

func TestAutoOldFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	os.WriteFile(p, []byte(strings.ReplaceAll(lab240Cfg, "%DIR%", dir)), 0o600)
	c, _ := Parse(p)
	b := &runner{c: c, unknown: map[string]bool{}}
	a := AutoDev{IEEE: "0xe1", Z2M: "0xe1", DevID: "zds1", Profile: "lab240"} // no model, no exposes
	if _, err := c.AutoDevice(a); err == nil {                                // no exposes yet: no sensors, it does not start
		t.Fatal("started with no sensors")
	}
	b.autos = []AutoDev{a}
	// bridge/devices: made with its sensors, the same name
	d, old := b.pick(labdev("donoff-zds1820", Expose{Property: "temperature"}))
	if d == nil || old != nil || d.DevID != "zds1" || names(d) != "temp_out:temperature:temp zb_lqi:linkquality:lqi" {
		t.Fatalf("an old entry: %+v %v", d, old)
	}
	if b.autos[0].Model != "donoff-zds1820" || len(b.autos[0].Exposes) != 2 {
		t.Errorf("not filled: %+v", b.autos[0])
	}
}

func TestAnnounced(t *testing.T) {
	c := &Config{Base: "zigbee2mqtt", Auto: &Auto{User: "donoff"}, Profiles: map[string]*Profile{"l": {Reinterview: true}, "x": {}}}
	b := &runner{c: c, interviewed: map[string]time.Time{}, autos: []AutoDev{{IEEE: "0xe1", DevID: "zds1", Profile: "l"}, {IEEE: "0xe2", DevID: "t1", Profile: "x"}}}
	b.announced([]byte(`{"type":"device_announce","data":{"ieee_address":"0xe2"}}`))
	b.announced([]byte(`{"type":"device_joined","data":{"ieee_address":"0xe1"}}`))
	if len(b.interviewed) != 0 {
		t.Fatalf("interviewed: %v", b.interviewed)
	}
	b.interviewed["0xe1"] = time.Now() // asked a moment ago: not again
	b.announced([]byte(`{"type":"device_announce","data":{"ieee_address":"0xE1"}}`))
	if time.Since(b.interviewed["0xe1"]) > time.Second {
		t.Fatal("changed")
	}
}

// A device of sensors only keeps its settings (tz) too.
func TestSensorsOnlySaved(t *testing.T) {
	dir := t.TempDir()
	d := &Device{Z2M: "0xe1", User: "donoff", DevID: "zds1", Sensors: []Sensor{{Name: "temp_out", Fields: []string{"temperature"}, Div: 1, Mult: 100}}}
	store := filepath.Join(dir, "donoff_zds1.json")
	now := time.Now()
	s := NewState(d, "t", now)
	if err := s.LoadSchedule(store); err != nil {
		t.Fatal(err)
	}
	if r := s.Command("tz=5;", now); r.Info != "N:tz=5" {
		t.Fatalf("%+v", r)
	}
	s2 := NewState(d, "t", now)
	if err := s2.LoadSchedule(store); err != nil {
		t.Fatal(err)
	}
	if a := s2.Command("sh tz", now).Info; a != "tz=5" {
		t.Errorf("after a restart: %s", a)
	}
}
