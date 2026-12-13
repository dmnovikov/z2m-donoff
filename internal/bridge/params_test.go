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
	return &c.Devices[2]
}

func TestParams(t *testing.T) {
	d := thermDevice(t)
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local)
	s := newState(d, "test", t0)
	if a := s.Command("sh tset", t0).Info; a != "tset=UNKNOWN" {
		t.Errorf("before any message: %q", a)
	}
	if a := s.Command("sh params", t0).Info; a != "params=tset(5..35/0.5C),preset(manual|auto|temporary_manual),deadzone(0.1..10/0.1C),tsource(internal|external|both)" {
		t.Errorf("sh params: %q", a)
	}
	_, ch, _ := s.Feed([]byte(`{"local_temperature":23.6,"current_heating_setpoint":21,"preset":"manual","running_state":"heat","system_mode":"heat","linkquality":240}`), t0)
	if len(ch) != 1 || ch[0] != (Msg{Sub: "out/relays/r1", Payload: "1"}) {
		t.Errorf("first message: %v", ch)
	}
	r := s.Round(t0.Add(time.Second))
	for sub, want := range map[string]string{"out/sensors/temp_out": "23.60", "out/sensors/temp_set": "21.00", "out/sensors/heating": "1"} {
		if m, ok := find(r, sub); !ok || m.Payload != want {
			t.Errorf("%s = %q, want %q", sub, m.Payload, want)
		}
	}
	if a := s.Command("sh tset", t0).Info; a != "tset=21" {
		t.Errorf("sh tset: %q", a)
	}

	t1 := t0.Add(10 * time.Second)
	for in, want := range map[string]string{
		"tset=40": "E:not set, 5..35/0.5 wait", "tset=x": "E:not set, NUMBER wait", "tset=22.3": "E:not set, step 0.5",
		"preset=eco": "E:not set, manual|auto|temporary_manual wait",
	} {
		t1 = t1.Add(2 * time.Second)
		if rep := s.Command(in, t1); rep.Info != want || rep.Set != nil {
			t.Errorf("%s: %+v, want %q", in, rep, want)
		}
	}
	t1 = t1.Add(2 * time.Second)
	rep := s.Command("tset=22,5;", t1)
	if rep.Info != "" || rep.Set["current_heating_setpoint"] != 22.5 || rep.Param != "tset" || rep.Relay != -1 {
		t.Fatalf("tset=22,5: %+v", rep)
	}
	if _, ch, _ = s.Feed([]byte(`{"current_heating_setpoint":22.5}`), t1.Add(time.Second)); len(ch) != 1 || ch[0] != (Msg{Sub: "out/info", Payload: "I:tset=22.5"}) {
		t.Errorf("confirmation: %v", ch)
	}
	if e := s.ParamUnconfirmed("tset", t1.Add(ConfirmWait)); e != "" {
		t.Errorf("confirmed, but %q", e)
	}
	t2 := t1.Add(10 * time.Second)
	if rep = s.Command("preset=AUTO", t2); rep.Set["preset"] != "auto" {
		t.Fatalf("preset: %+v", rep)
	}
	if e := s.ParamUnconfirmed("preset", t2.Add(time.Second)); e != "" {
		t.Errorf("too early: %q", e)
	}
	if e := s.ParamUnconfirmed("preset", t2.Add(ConfirmWait)); e != "E:preset no answer from zigbee" {
		t.Errorf("unconfirmed: %q", e)
	}
	if !strings.Contains(s.Meta(), `"params":[{"name":"tset","unit":"C","min":5,"max":35,"step":0.5}`) {
		t.Error(s.Meta())
	}
	if _, ch, _ = s.Feed([]byte(`{"running_state":"idle"}`), t2.Add(6*time.Second)); len(ch) != 0 {
		t.Errorf("idle: %v", ch)
	}
	if m, _ := find(s.Round(t2.Add(7*time.Second)), "out/sensors/heating"); m.Payload != "0" {
		t.Errorf("heating after idle: %q", m.Payload)
	}
}

func TestParamConfigChecks(t *testing.T) {
	dir := t.TempDir()
	head := `{"source":{"server":"tcp://a:1"},"target":{"server":"tcp://b:1"},"devices":[{"z2m":"x","user":"donoff","dev_id":"a","relays":[{"name":"r1","property":"state"}],"sensors":[{"name":"t","fields":["t"]}],"params":[`
	for name, p := range map[string]string{
		"noprop":   `{"name":"tset","min":1,"max":2}`,
		"range":    `{"name":"tset","property":"x","min":2,"max":1}`,
		"both":     `{"name":"tset","property":"x","min":1,"max":2,"values":["a"]}`,
		"reserved": `{"name":"tsensor","property":"x","values":["a"]}`,
		"sched":    `{"name":"lschm","property":"x","values":["a"]}`,
		"relay":    `{"name":"r2","property":"x","values":["a"]}`,
		"sensor":   `{"name":"t","property":"x","values":["a"]}`,
		"twice":    `{"name":"a","property":"x","values":["a"]},{"name":"a","property":"y","values":["a"]}`,
	} {
		f := filepath.Join(dir, name+".json")
		os.WriteFile(f, []byte(head+p+`]}]}`), 0o600)
		if _, err := Parse(f); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	f := filepath.Join(dir, "ok.json")
	os.WriteFile(f, []byte(head+`{"name":"tset","property":"x","min":5,"max":35}]}]}`), 0o600)
	if _, err := Parse(f); err != nil {
		t.Errorf("ok: %v", err)
	}
}
