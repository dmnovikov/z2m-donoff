// Package bridge turns zigbee2mqtt device messages into donoff devices: out/sensors/..., out/status,
// out/meta, out/time_up, and answers in/params like the donoff2 firmware.
package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Broker is one MQTT server. The password is read from PasswordFile, so the config can be shown.
type Broker struct {
	Server       string `json:"server"` // tcp://host:port
	User         string `json:"user,omitempty"`
	PasswordFile string `json:"password_file,omitempty"` // a bare name: in $CREDENTIALS_DIRECTORY (systemd LoadCredential), else next to the config
	password     string
}

// Sensor is one donoff value made of one or two words of the zigbee2mqtt message.
//
// raw = Fields[0] (or Fields[0]<<16 | Fields[1], high word first); value = raw / Div;
// the donoff raw value (the "val" of _json) is round(value * Mult), printed with log10(Mult) decimals.
type Sensor struct {
	Name   string   `json:"name"`             // jsy_voltage -> out/sensors/jsy_voltage
	Fields []string `json:"fields"`           // keys of the zigbee2mqtt JSON
	Div    float64  `json:"div,omitempty"`    // 1 if omitted
	Mult   int64    `json:"mult,omitempty"`   // Div if omitted (rounded), at least 1
	Signed bool     `json:"signed,omitempty"` // a one-word register is int16
	Unit   string   `json:"unit,omitempty"`
	Key    string   `json:"key,omitempty"`    // the name inside the group JSON, Name if omitted
	SType  int      `json:"s_type,omitempty"` // s_type of _json, as in donoff2
	Reg    int      `json:"reg,omitempty"`    // reg of out/meta
}

// Relay is one on/off property of the device shown as a donoff relay r<N>.
type Relay struct {
	Name     string `json:"name"`          // r1, r2, ... in order
	Property string `json:"property"`      // zigbee2mqtt property, "state" for most plugs and switches
	On       string `json:"on,omitempty"`  // its "on" value, "ON" if omitted
	Off      string `json:"off,omitempty"` // "OFF" if omitted
}

// Device is one zigbee2mqtt device shown as one donoff device.
type Device struct {
	Z2M      string   `json:"z2m"`              // friendly name or IEEE address in zigbee2mqtt
	User     string   `json:"user"`             // donoff topic prefix /<user>/<dev_id>/
	DevID    string   `json:"dev_id"`           //
	Type     string   `json:"type,omitempty"`   // "type" of out/meta
	Stale    int      `json:"stale,omitempty"`  // seconds without a message before the values turn to -127
	Group    string   `json:"group,omitempty"`  // out/sensors/<group>: all values in one JSON, like jsy_json
	Sensors  []Sensor `json:"sensors"`          //
	Relays   []Relay  `json:"relays,omitempty"` //
	Poll     int      `json:"poll,omitempty"`   // seconds between /get requests, 0 = never
	Get      []string `json:"get,omitempty"`    // properties of /get, the relay properties if omitted
	ClientID string   `json:"client_id,omitempty"`
}

// Config of the bridge.
type Config struct {
	Source   Broker   `json:"source"`              // the zigbee2mqtt broker
	Target   Broker   `json:"target"`              // the donoff broker
	Base     string   `json:"base_topic"`          // zigbee2mqtt base topic, "zigbee2mqtt" if omitted
	Interval int      `json:"interval,omitempty"`  // seconds between rounds, 10 if omitted
	StateDir string   `json:"state_dir,omitempty"` // saved settings (schedules), /var/lib/z2m-donoff if omitted
	Devices  []Device `json:"devices"`
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// Load reads and checks a config file and the password files it names.
func Load(path string) (*Config, error) {
	c, err := Parse(path)
	if err != nil {
		return nil, err
	}
	for _, br := range []*Broker{&c.Source, &c.Target} {
		if br.PasswordFile == "" {
			continue
		}
		pf := br.PasswordFile
		if !filepath.IsAbs(pf) {
			dir := os.Getenv("CREDENTIALS_DIRECTORY")
			if dir == "" {
				dir = filepath.Dir(path)
			}
			pf = filepath.Join(dir, pf)
		}
		p, err := os.ReadFile(pf)
		if err != nil {
			return nil, err
		}
		br.password = strings.TrimSpace(string(p))
	}
	return c, nil
}

// Parse reads and checks a config file without the password files.
func Parse(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) check() error {
	if c.Base == "" {
		c.Base = "zigbee2mqtt"
	}
	if c.Interval == 0 {
		c.Interval = 10
	}
	if c.StateDir == "" {
		c.StateDir = "/var/lib/z2m-donoff"
	}
	if c.Interval < 1 || c.Interval > 3600 {
		return errors.New("interval must be 1..3600")
	}
	if c.Source.Server == "" || c.Target.Server == "" {
		return errors.New("source.server and target.server are required")
	}
	if len(c.Devices) == 0 {
		return errors.New("no devices")
	}
	seen := map[string]bool{}
	for i := range c.Devices {
		d := &c.Devices[i]
		if d.Z2M == "" || strings.ContainsAny(d.Z2M, "#+") {
			return fmt.Errorf("device %d: bad z2m name %q", i, d.Z2M)
		}
		if !nameRe.MatchString(d.User) || !nameRe.MatchString(d.DevID) {
			return fmt.Errorf("device %d: user and dev_id must match %s", i, nameRe)
		}
		if seen[d.User+"/"+d.DevID] {
			return fmt.Errorf("device %d: /%s/%s used twice", i, d.User, d.DevID)
		}
		seen[d.User+"/"+d.DevID] = true
		if d.Stale == 0 {
			d.Stale = 60
		}
		if d.Type == "" {
			d.Type = "z2m"
		}
		if d.Group != "" && !nameRe.MatchString(d.Group) {
			return fmt.Errorf("device %d: bad group %q", i, d.Group)
		}
		if len(d.Sensors) == 0 && len(d.Relays) == 0 {
			return fmt.Errorf("device %d: no sensors and no relays", i)
		}
		if d.Poll != 0 && (d.Poll < 5 || d.Poll > 86400) {
			return fmt.Errorf("device %d: poll must be 5..86400 seconds", i)
		}
		if len(d.Relays) > 9 {
			return fmt.Errorf("device %d: at most 9 relays", i)
		}
		for j := range d.Relays {
			r := &d.Relays[j]
			if r.Name != fmt.Sprintf("r%d", j+1) {
				return fmt.Errorf("device %d: relay %d must be named r%d", i, j, j+1)
			}
			if r.Property == "" {
				return fmt.Errorf("relay %s: no property", r.Name)
			}
			if r.On == "" {
				r.On = "ON"
			}
			if r.Off == "" {
				r.Off = "OFF"
			}
		}
		names := map[string]bool{}
		for j := range d.Sensors {
			s := &d.Sensors[j]
			if !nameRe.MatchString(s.Name) || names[s.Name] {
				return fmt.Errorf("device %d sensor %d: bad or repeated name %q", i, j, s.Name)
			}
			names[s.Name] = true
			if len(s.Fields) < 1 || len(s.Fields) > 2 {
				return fmt.Errorf("sensor %s: fields must hold one or two keys", s.Name)
			}
			if s.Div == 0 {
				s.Div = 1
			}
			if s.Div < 0 {
				return fmt.Errorf("sensor %s: div must be positive", s.Name)
			}
			if s.Mult == 0 {
				s.Mult = int64(s.Div + 0.5)
			}
			if s.Mult < 1 {
				s.Mult = 1
			}
			if s.Key == "" {
				s.Key = s.Name
			}
		}
	}
	return nil
}
