package bridge

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRTUFrames(t *testing.T) {
	// the example of the JSY-MK-333 manual: read the three phase voltages of unit 1
	if got := rtuRequest(1, 3, 0x0100, 3); !bytes.Equal(got, []byte{1, 3, 1, 0, 0, 3, 0x04, 0x37}) {
		t.Fatalf("request % x", got)
	}
	ans := []byte{1, 3, 6, 0x56, 0x11, 0x56, 0x22, 0x56, 0x33}
	c := crc16(ans)
	ans = append(ans, byte(c), byte(c>>8))
	v, err := rtuParse(1, 3, 3, ans)
	if err != nil || len(v) != 3 || v[0] != 0x5611 || v[2] != 0x5633 {
		t.Fatalf("parse: %v %v", v, err)
	}
	bad := append([]byte{}, ans...)
	bad[4] ^= 1
	if _, err := rtuParse(1, 3, 3, bad); err == nil || !strings.Contains(err.Error(), "CRC") {
		t.Errorf("bad CRC: %v", err)
	}
	if _, err := rtuParse(1, 3, 3, nil); err == nil || err.Error() != "no answer" {
		t.Errorf("nothing: %v", err)
	}
	ex := []byte{1, 0x83, 2}
	c = crc16(ex)
	ex = append(ex, byte(c), byte(c>>8))
	if _, err := rtuParse(1, 3, 3, ex); err == nil || err.Error() != "modbus exception 2" {
		t.Errorf("exception: %v", err)
	}
	if _, err := rtuParse(2, 3, 3, ans); err == nil {
		t.Error("another unit's answer taken")
	}
}

// fakeLine answers each request with regs[start+i] = start+i.
type fakeLine struct{ out bytes.Buffer }

func (f *fakeLine) Write(p []byte) (int, error) {
	start, n := int(p[2])<<8|int(p[3]), int(p[4])<<8|int(p[5])
	a := []byte{p[0], p[1], byte(2 * n)}
	for i := 0; i < n; i++ {
		a = append(a, byte((start+i)>>8), byte(start+i))
	}
	c := crc16(a)
	f.out.Write(append(a, byte(c), byte(c>>8)))
	return len(p), nil
}
func (f *fakeLine) Read(p []byte) (int, error) { return f.out.Read(p) }
func (f *fakeLine) Flush() error               { f.out.Reset(); return nil }
func (f *fakeLine) Close() error               { return nil }

func TestModbusDevice(t *testing.T) {
	cfg := `{"target": {"server": "tcp://127.0.0.1:1883"}, "devices": [{"user": "donoff", "dev_id": "jsy3f1",
	  "modbus": {"port": "/dev/ttyS4", "unit": 1, "blocks": [[256, 42]]},
	  "sensors": [{"name": "u_a", "fields": ["0x0100"], "div": 100},
	              {"name": "p_total", "fields": ["0x0109", "0x010a"]}]}]}`
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(cfg), 0o644)
	c, err := Parse(p)
	if err != nil {
		t.Fatal(err)
	}
	d := &c.Devices[0]
	if c.HasZ2M() || d.Modbus.Baud != 9600 || d.Modbus.Parity != "N" || d.Modbus.Function != 3 || d.Type != "modbus" {
		t.Fatalf("defaults: %+v %+v", d, d.Modbus)
	}
	b := &bus{l: &fakeLine{}, m: *d.Modbus}
	payload, err := b.poll(*d.Modbus)
	if err != nil {
		t.Fatal(err)
	}
	s := newState(d, "test", time.Now())
	if n, _, err := s.Feed(payload, time.Now()); err != nil || n != 2 {
		t.Fatalf("feed %d %v", n, err)
	}
	if a := s.Command("sh u_a", time.Now()).Info; a != "u_a=2.56" { // 0x0100 = 256 -> /100
		t.Error(a)
	}
	if a := s.Command("sh p_total", time.Now()).Info; a != "p_total=17367306" { // 0x0109<<16 | 0x010a
		t.Error(a)
	}
	for _, bad := range []string{
		`"modbus": {"port": "/dev/ttyS4", "unit": 1, "blocks": [[256, 2]]}, "sensors": [{"name": "x", "fields": ["0x0109"]}]`,
		`"modbus": {"port": "ttyS4", "unit": 1, "blocks": [[256, 2]]}, "sensors": [{"name": "x", "fields": ["0x0100"]}]`,
		`"modbus": {"port": "/dev/ttyS4", "unit": 0, "blocks": [[256, 2]]}, "sensors": [{"name": "x", "fields": ["0x0100"]}]`,
		`"modbus": {"port": "/dev/ttyS4", "unit": 1, "parity": "X", "blocks": [[256, 2]]}, "sensors": [{"name": "x", "fields": ["0x0100"]}]`,
		`"z2m": "a", "modbus": {"port": "/dev/ttyS4", "unit": 1, "blocks": [[256, 2]]}, "sensors": [{"name": "x", "fields": ["0x0100"]}]`,
	} {
		os.WriteFile(p, []byte(`{"target": {"server": "tcp://x:1883"}, "devices": [{"user": "u", "dev_id": "d", `+bad+`}]}`), 0o644)
		if _, err := Parse(p); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}
