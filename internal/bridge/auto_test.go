package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	z.Def = &struct {
		Model  string `json:"model"`
		Vendor string `json:"vendor"`
	}{Model: model, Vendor: "Tuya"}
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
	if d := b.pick(zdev("0xA1", "0xa1", "X5H-GB-B")); d != nil { // in devices (the address in another case)
		t.Errorf("a known device added: %+v", d)
	}
	if d := b.pick(zdev("0xb1", "0xb1", "TS011F")); d != nil {
		t.Errorf("no profile, added: %+v", d)
	}
	z := zdev("0xc1", "0xc1", "X5H-GB-B")
	z.Interview = false
	if d := b.pick(z); d != nil {
		t.Error("added before the interview")
	}
	z.Interview = true
	d := b.pick(z)
	if d == nil || d.DevID != "thermzb2" || d.User != "donoff" || d.Z2M != "0xc1" || d.Thermostat == nil || len(d.Relays) != 1 {
		t.Fatalf("added: %+v", d)
	}
	if d := b.pick(z); d != nil {
		t.Error("added twice")
	}
	if d := b.pick(zdev("0xc2", "0xc2", "X5H-GB-B")); d == nil || d.DevID != "thermzb4" { // thermzb3 is taken
		t.Errorf("the next: %+v", d)
	}
	if d := b.pick(zdev("0xc1", "kitchen", "X5H-GB-B")); d != nil { // renamed: the same device
		t.Errorf("renamed, added again: %+v", d)
	}
	l, err := LoadAuto(c)
	if err != nil || len(l) != 2 || l[0] != (AutoDev{IEEE: "0xc1", Z2M: "kitchen", DevID: "thermzb2", Profile: "x5h"}) || l[1].DevID != "thermzb4" {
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
