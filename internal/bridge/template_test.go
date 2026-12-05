package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const tmplCfg = `{"source": {"server": "tcp://127.0.0.1:1883"}, "target": {"server": "tcp://127.0.0.1:1883"},
 "templates": {
  "jsy1":   {"type": "jsy-zigbee", "group": "jsy_json", "sensors": [{"name": "jsy_voltage", "fields": ["val1_l1"], "div": 100}]},
  "jsy333": {"type": "jsy333-zigbee", "group": "jsy3_json", "sensors": [{"name": "jsy3_ua", "fields": ["val1_l1"], "div": 100},
             {"name": "jsy3_e", "fields": ["val8_l1", "val9_l1"], "div": 100}]}},
 "devices": [{"z2m": "0x1", "user": "donoff", "dev_id": "zb1", "template": "jsy333",
   "sensors": [{"name": "zb_lqi", "fields": ["linkquality"]}]},
  {"z2m": "0x2", "user": "donoff", "dev_id": "zb2", "template": "jsy333", "sensors": []}]}`

func TestTemplate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	os.WriteFile(p, []byte(tmplCfg), 0o644)
	c, err := Parse(p)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s := NewState(&c.Devices[0], "t", now)
	other := NewState(&c.Devices[1], "t", now)
	if err := s.LoadSchedule(filepath.Join(dir, "zb1.json")); err != nil {
		t.Fatal(err)
	}
	msg := []byte(`{"val1_l1": 22033, "val8_l1": 1, "val9_l1": 2, "linkquality": 200}`)
	s.Feed(msg, now)
	if a := s.Command("sh jsy3_e", now).Info; a != "jsy3_e=655.38" { // (1<<16 | 2) / 100
		t.Error(a)
	}
	if a := s.Command("sh template", now).Info; a != "template=jsy333, templates=jsy1,jsy333" {
		t.Error(a)
	}
	if r := s.Command("template=nope", now); !strings.HasPrefix(r.Info, "E:no such template") || r.Meta {
		t.Errorf("%+v", r)
	}
	now = now.Add(2 * time.Second)
	r := s.Command("template=jsy1;", now)
	if r.Info != "N:template=jsy1" || !r.Meta {
		t.Fatalf("%+v", r)
	}
	if a := s.Command("sh sensors", now).Info; a != "sensors=jsy_voltage,zb_lqi" {
		t.Error(a)
	}
	if !strings.Contains(s.Meta(), `"type":"jsy-zigbee","link":"zigbee","template":"jsy1"`) {
		t.Error(s.Meta())
	}
	if a := s.Command("sh jsy_voltage", now).Info; !strings.Contains(a, "-127") && !strings.Contains(a, "none") {
		t.Logf("old values dropped: %s", a)
	}
	s.Feed(msg, now)
	if a := s.Command("sh jsy_voltage", now).Info; a != "jsy_voltage=220.33" {
		t.Error(a)
	}
	// the other device keeps its layout
	if a := other.Command("sh sensors", now).Info; a != "sensors=jsy3_ua,jsy3_e" {
		t.Error(a)
	}
	// saved: a restart takes jsy1
	c2, _ := Parse(p)
	s2 := NewState(&c2.Devices[0], "t", now)
	if err := s2.LoadSchedule(filepath.Join(dir, "zb1.json")); err != nil {
		t.Fatal(err)
	}
	if a := s2.Command("sh template", now).Info; !strings.HasPrefix(a, "template=jsy1,") {
		t.Error(a)
	}
	// a device without templates refuses
	if r := NewState(plugDevice(t), "t", now).Command("template=jsy1", now.Add(time.Hour)); r.Info != "E:params error" {
		t.Error(r.Info)
	}
	for _, bad := range []string{`"template": "x"`, `"template": "jsy333", "modbus": {"port": "/dev/ttyS4", "unit": 1, "blocks": [[0, 9]]}`} {
		os.WriteFile(p, []byte(strings.Replace(tmplCfg, `"template": "jsy333", "sensors": []`, bad+`, "sensors": []`, 1)), 0o644)
		if _, err := Parse(p); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
