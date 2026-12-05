package bridge

// A Modbus RTU source: the bridge itself polls a device on a serial port (RS-485) and feeds its registers
// to the same sensor table as a zigbee2mqtt message. A register is the field "0x0100" (hex, 4 digits),
// so a sensor reads it as {"fields": ["0x0100"]} and a 32-bit value as {"fields": ["0x0109", "0x010a"]}
// (high word first, as everywhere in the sensor table).

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Modbus of a device: where and how to poll it.
type Modbus struct {
	Port     string   `json:"port"`               // /dev/ttyS4
	Baud     int      `json:"baud"`               // 9600 if omitted
	Parity   string   `json:"parity,omitempty"`   // N (default), E or O; 8 data bits, 1 stop bit
	Unit     int      `json:"unit"`               // slave address 1..247
	Function int      `json:"function,omitempty"` // 3 (holding, default) or 4 (input)
	Blocks   [][2]int `json:"blocks"`             // [start, count] ranges read each poll, count 1..125
	Timeout  int      `json:"timeout_ms,omitempty"`
}

var bauds = map[int]bool{1200: true, 2400: true, 4800: true, 9600: true, 19200: true, 38400: true, 57600: true, 115200: true}

func (m *Modbus) check() error {
	if !strings.HasPrefix(m.Port, "/dev/") || strings.Contains(m.Port, "..") {
		return fmt.Errorf("modbus port must be /dev/...: %q", m.Port)
	}
	if m.Baud == 0 {
		m.Baud = 9600
	}
	if !bauds[m.Baud] {
		return fmt.Errorf("modbus baud %d not supported", m.Baud)
	}
	m.Parity = strings.ToUpper(m.Parity)
	if m.Parity == "" {
		m.Parity = "N"
	}
	if m.Parity != "N" && m.Parity != "E" && m.Parity != "O" {
		return fmt.Errorf("modbus parity must be N, E or O")
	}
	if m.Unit < 1 || m.Unit > 247 {
		return fmt.Errorf("modbus unit must be 1..247")
	}
	if m.Function == 0 {
		m.Function = 3
	}
	if m.Function != 3 && m.Function != 4 {
		return fmt.Errorf("modbus function must be 3 or 4")
	}
	if len(m.Blocks) == 0 {
		return errors.New("modbus: no blocks")
	}
	for _, b := range m.Blocks {
		if b[0] < 0 || b[0] > 0xffff || b[1] < 1 || b[1] > 125 || b[0]+b[1] > 0x10000 {
			return fmt.Errorf("modbus block %v: start 0..65535, count 1..125", b)
		}
	}
	if m.Timeout == 0 {
		m.Timeout = 1000
	}
	if m.Timeout < 50 || m.Timeout > 10000 {
		return fmt.Errorf("modbus timeout_ms must be 50..10000")
	}
	return nil
}

// regKey: the field name of a register, "0x0100".
func regKey(r int) string { return fmt.Sprintf("0x%04x", r) }

// has: the register is read by one of the blocks.
func (m *Modbus) has(key string) bool {
	var r int
	if _, err := fmt.Sscanf(strings.ToLower(key), "0x%x", &r); err != nil || regKey(r) != strings.ToLower(key) {
		return false
	}
	for _, b := range m.Blocks {
		if r >= b[0] && r < b[0]+b[1] {
			return true
		}
	}
	return false
}

func crc16(b []byte) uint16 {
	c := uint16(0xffff)
	for _, x := range b {
		c ^= uint16(x)
		for i := 0; i < 8; i++ {
			if c&1 != 0 {
				c = c>>1 ^ 0xa001
			} else {
				c >>= 1
			}
		}
	}
	return c
}

// rtuRequest: the frame of "read n registers from start".
func rtuRequest(unit, fn, start, n int) []byte {
	p := []byte{byte(unit), byte(fn), byte(start >> 8), byte(start), byte(n >> 8), byte(n)}
	c := crc16(p)
	return append(p, byte(c), byte(c>>8))
}

// rtuParse checks the answer to rtuRequest and returns its registers.
func rtuParse(unit, fn, n int, r []byte) ([]uint16, error) {
	if len(r) >= 5 && r[0] == byte(unit) && r[1] == byte(fn|0x80) {
		if crc16(r[:3]) == binary.LittleEndian.Uint16(r[3:5]) {
			return nil, fmt.Errorf("modbus exception %d", r[2])
		}
	}
	want := 5 + 2*n
	if len(r) < want {
		if len(r) == 0 {
			return nil, errors.New("no answer")
		}
		return nil, fmt.Errorf("short answer % x", r)
	}
	r = r[:want]
	if crc16(r[:want-2]) != binary.LittleEndian.Uint16(r[want-2:]) {
		return nil, fmt.Errorf("bad CRC % x", r)
	}
	if r[0] != byte(unit) || r[1] != byte(fn) || int(r[2]) != 2*n {
		return nil, fmt.Errorf("unexpected answer % x", r)
	}
	v := make([]uint16, n)
	for i := range v {
		v[i] = binary.BigEndian.Uint16(r[3+2*i:])
	}
	return v, nil
}

// line is a serial port: its settings and a lock, as several devices may share one bus.
type line interface {
	io.ReadWriter
	Flush() error
	Close() error
}

type bus struct {
	mu sync.Mutex
	l  line
	m  Modbus // the settings it was opened with
}

var (
	busesMu sync.Mutex
	buses   = map[string]*bus{}
)

func getBus(m Modbus) (*bus, error) {
	busesMu.Lock()
	defer busesMu.Unlock()
	if b := buses[m.Port]; b != nil {
		if b.m.Baud != m.Baud || b.m.Parity != m.Parity {
			return nil, fmt.Errorf("%s: opened as %d %s, wanted %d %s", m.Port, b.m.Baud, b.m.Parity, m.Baud, m.Parity)
		}
		return b, nil
	}
	l, err := openSerial(m.Port, m.Baud, m.Parity)
	if err != nil {
		return nil, err
	}
	b := &bus{l: l, m: m}
	buses[m.Port] = b
	return b, nil
}

// readAnswer reads until the frame is complete (want bytes, or an exception frame) or the time is out.
func readAnswer(l line, want int, timeout time.Duration) []byte {
	var r []byte
	buf := make([]byte, 256)
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		n, _ := l.Read(buf) // the port returns after 0.1 s without data (VTIME)
		r = append(r, buf[:n]...)
		if len(r) >= want || (len(r) >= 5 && r[1]&0x80 != 0) {
			break
		}
	}
	return r
}

// poll reads all the blocks of m and returns them as a zigbee2mqtt-like JSON message: {"0x0100": 22033, ...}.
func (b *bus) poll(m Modbus) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]uint16{}
	for _, bl := range m.Blocks {
		b.l.Flush()
		if _, err := b.l.Write(rtuRequest(m.Unit, m.Function, bl[0], bl[1])); err != nil {
			return nil, err
		}
		r := readAnswer(b.l, 5+2*bl[1], time.Duration(m.Timeout)*time.Millisecond)
		v, err := rtuParse(m.Unit, m.Function, bl[1], r)
		if err != nil {
			return nil, fmt.Errorf("unit %d fn %d 0x%04x+%d: %w", m.Unit, m.Function, bl[0], bl[1], err)
		}
		for i, x := range v {
			out[regKey(bl[0]+i)] = x
		}
		time.Sleep(5 * time.Millisecond) // the silent interval between frames
	}
	return json.Marshal(out)
}
