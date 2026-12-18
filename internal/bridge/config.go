// Package bridge turns zigbee2mqtt device messages into donoff devices: out/sensors/..., out/status,
// out/meta, out/time_up, and answers in/params like the donoff2 firmware.
package bridge

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
	// Map: a text value of zigbee2mqtt as a number, "running_state": {"heat": 1, "idle": 0}; one field only
	Map map[string]float64 `json:"map,omitempty"`
}

// Relay is one on/off property of the device shown as a donoff relay r<N>.
type Relay struct {
	Name     string `json:"name"`          // r1, r2, ... in order
	Property string `json:"property"`      // zigbee2mqtt property, "state" for most plugs and switches
	On       string `json:"on,omitempty"`  // its "on" value, "ON" if omitted; read_only: "heat|cool", any of them
	Off      string `json:"off,omitempty"` // "OFF" if omitted
	// ReadOnly: shown, never switched (r11/r10 refused, no rule drives it): the heater of a thermostat
	// device, running_state heat/idle, so its card looks as the one of a donoff thermostat
	ReadOnly bool `json:"read_only,omitempty"`
}

// Device is one zigbee2mqtt device shown as one donoff device.
type Device struct {
	Z2M      string   `json:"z2m,omitempty"`      // friendly name or IEEE address in zigbee2mqtt (or modbus)
	Modbus   *Modbus  `json:"modbus,omitempty"`   // a Modbus RTU device polled by the bridge itself (modbus.go)
	User     string   `json:"user"`               // donoff topic prefix /<user>/<dev_id>/
	DevID    string   `json:"dev_id"`             //
	Type     string   `json:"type,omitempty"`     // "type" of out/meta
	Stale    int      `json:"stale,omitempty"`    // seconds without a message before the values turn to -127
	Group    string   `json:"group,omitempty"`    // out/sensors/<group>: all values in one JSON, like jsy_json
	Sensors  []Sensor `json:"sensors"`            //
	Template string   `json:"template,omitempty"` // a layout of "templates" at start; "template=<name>;" changes it
	Profile  string   `json:"profile,omitempty"`  // a model of "profiles": what the device leaves out comes from it

	own       []Sensor // with a template: the device's own sensors, after those of the template
	baseType  string
	baseGroup string
	templates map[string]*Template
	Relays    []Relay  `json:"relays,omitempty"` //
	Poll      int      `json:"poll,omitempty"`   // seconds between /get requests, 0 = never
	Get       []string `json:"get,omitempty"`    // properties of /get, the relay properties if omitted
	// Thermostat: the device regulates by itself (a wall thermostat); hotter, ctempl... go to it (devthermo.go)
	Thermostat *DevThermo `json:"thermostat,omitempty"`
	ClientID   string     `json:"client_id,omitempty"`
}

// Config of the bridge.
type Config struct {
	Source   Broker   `json:"source"`              // the zigbee2mqtt broker
	Target   Broker   `json:"target"`              // the donoff broker
	Base     string   `json:"base_topic"`          // zigbee2mqtt base topic, "zigbee2mqtt" if omitted
	Interval int      `json:"interval,omitempty"`  // seconds between rounds, 10 if omitted
	StateDir string   `json:"state_dir,omitempty"` // saved settings (schedules), /var/lib/z2m-donoff if omitted
	Devices  []Device `json:"devices"`
	// Templates: layouts a device takes with "template": a PTVO module sends val1..val9 of whatever sensor its NAPI-C reads
	Templates map[string]*Template `json:"templates,omitempty"`
	// Profiles: the description of a model (a Tuya thermostat), shared by the devices of that model
	Profiles map[string]*Profile `json:"profiles,omitempty"`
	// Auto: a zigbee2mqtt device of a model of some profile, not in devices, is added by itself (auto.go)
	Auto *Auto `json:"auto,omitempty"`

	seen map[string]bool // /user/dev_id taken
}

// Profile: what devices of one model share. Fixed at start, unlike a template. A device takes from it
// type, stale, group, poll, get, relays and thermostat when it has none of its own; its sensors come
// first, the device's own sensors after them.
type Profile struct {
	Models   []string          `json:"models,omitempty"`   // zigbee2mqtt models ("X5H-GB-B") that "auto" adds with it
	Prefix   string            `json:"prefix,omitempty"`   // dev_id of those: prefix + number, thermzb2
	Prefixes map[string]string `json:"prefixes,omitempty"` // model -> prefix, for a profile of several models
	// Exposes: the sensors are made from what zigbee2mqtt says the device has (auto devices only)
	Exposes []ExposeRule `json:"exposes,omitempty"`
	// Reinterview: zigbee2mqtt interviews the device again when it announces itself (it rebooted),
	// as its model and endpoints can change with what is connected to it
	Reinterview bool       `json:"reinterview,omitempty"`
	Type        string     `json:"type,omitempty"`
	Stale       int        `json:"stale,omitempty"`
	Group       string     `json:"group,omitempty"`
	Sensors     []Sensor   `json:"sensors,omitempty"`
	Relays      []Relay    `json:"relays,omitempty"`
	Poll        int        `json:"poll,omitempty"`
	Get         []string   `json:"get,omitempty"`
	Thermostat  *DevThermo `json:"thermostat,omitempty"`
}

// applyProfile fills the device from its profile (copies: check() sets defaults in place).
func (d *Device) applyProfile(p *Profile) {
	d.Type, d.Group = cmp.Or(d.Type, p.Type), cmp.Or(d.Group, p.Group)
	d.Stale, d.Poll = cmp.Or(d.Stale, p.Stale), cmp.Or(d.Poll, p.Poll)
	d.Sensors = append(append([]Sensor{}, p.Sensors...), d.Sensors...)
	if len(d.Relays) == 0 {
		d.Relays = append([]Relay{}, p.Relays...)
	}
	if d.Get == nil {
		d.Get = append([]string(nil), p.Get...)
	}
	if d.Thermostat == nil && p.Thermostat != nil {
		t := *p.Thermostat
		d.Thermostat = &t
	}
}

// HasZ2M: some device comes from zigbee2mqtt (needs the source broker).
func (c *Config) HasZ2M() bool {
	if c.Auto != nil {
		return true
	}
	for _, d := range c.Devices {
		if d.Modbus == nil {
			return true
		}
	}
	return false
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
	if c.Target.Server == "" {
		return errors.New("target.server is required")
	}
	if c.Source.Server == "" && c.HasZ2M() {
		return errors.New("source.server is required for zigbee2mqtt devices")
	}
	if len(c.Devices) == 0 && c.Auto == nil {
		return errors.New("no devices")
	}
	c.seen = map[string]bool{}
	for i := range c.Devices {
		if err := c.checkDevice(i, &c.Devices[i]); err != nil {
			return err
		}
	}
	return c.checkAuto()
}

// checkDevice: the checks and defaults of one device; i numbers it in the errors. Also for a device
// added by "auto" while running.
func (c *Config) checkDevice(i int, d *Device) error {
	seen := c.seen
	if d.Profile != "" {
		p := c.Profiles[d.Profile]
		if p == nil {
			return fmt.Errorf("device %d: no profile %q", i, d.Profile)
		}
		d.applyProfile(p)
	}
	if d.Modbus != nil {
		if d.Z2M != "" {
			return fmt.Errorf("device %d: z2m or modbus, not both", i)
		}
		if err := d.Modbus.check(); err != nil {
			return fmt.Errorf("device %d: %w", i, err)
		}
		if len(d.Relays) > 0 || len(d.Get) > 0 || d.Thermostat != nil {
			return fmt.Errorf("device %d: a modbus device has no relays, get or thermostat", i)
		}
		for _, s := range d.Sensors {
			for _, f := range s.Fields {
				if !d.Modbus.has(f) {
					return fmt.Errorf("sensor %s: field %q is not a register of the modbus blocks (\"0x0100\")", s.Name, f)
				}
			}
		}
		if d.Type == "" {
			d.Type = "modbus"
		}
	} else if d.Z2M == "" || strings.ContainsAny(d.Z2M, "#+") {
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
	if len(d.Sensors) == 0 && len(d.Relays) == 0 && d.Template == "" && d.Thermostat == nil {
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
	if err := checkSensors(d.Sensors); err != nil {
		return fmt.Errorf("device %d: %w", i, err)
	}
	if d.Thermostat != nil {
		for _, r := range d.Relays {
			if !r.ReadOnly {
				return fmt.Errorf("device %d: a thermostat device has only read_only relays (its heater)", i)
			}
		}
		if err := d.Thermostat.check(); err != nil {
			return fmt.Errorf("device %d: %w", i, err)
		}
	}
	if d.Template != "" {
		if d.Modbus != nil {
			return fmt.Errorf("device %d: templates are for zigbee2mqtt devices", i)
		}
		if c.Templates[d.Template] == nil {
			return fmt.Errorf("device %d: no template %q", i, d.Template)
		}
		d.own, d.baseType, d.baseGroup, d.templates = d.Sensors, d.Type, d.Group, c.Templates
		chosen := d.Template // ApplyTemplate sets d.Template: check them all, then take the chosen one
		for name := range c.Templates {
			if err := d.ApplyTemplate(name); err != nil {
				return fmt.Errorf("device %d: %w", i, err)
			}
		}
		d.ApplyTemplate(chosen)
	}
	return nil
}

// checkSensors: names unique and well formed, the defaults of div, mult and key.
func checkSensors(list []Sensor) error {
	names := map[string]bool{}
	for j := range list {
		s := &list[j]
		if !nameRe.MatchString(s.Name) || names[s.Name] {
			return fmt.Errorf("sensor %d: bad or repeated name %q", j, s.Name)
		}
		names[s.Name] = true
		if len(s.Fields) < 1 || len(s.Fields) > 2 {
			return fmt.Errorf("sensor %s: fields must hold one or two keys", s.Name)
		}
		if s.Map != nil && len(s.Fields) != 1 {
			return fmt.Errorf("sensor %s: map needs one field", s.Name)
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
	return nil
}

// Template: a layout of the values of a device, chosen by "template=<name>" (a PTVO module sends
// val1..val9 of whatever sensor its NAPI-C is told to read: the layout follows that choice).
type Template struct {
	Type    string   `json:"type,omitempty"`  // out/meta type, the device's if omitted
	Group   string   `json:"group,omitempty"` // group JSON, the device's if omitted
	Sensors []Sensor `json:"sensors"`         // they come first, the device's own sensors (zb_lqi) after them
}

// ApplyTemplate makes the sensors, type and group of the device those of the template.
func (d *Device) ApplyTemplate(name string) error {
	t := d.templates[name]
	if t == nil {
		return fmt.Errorf("no template %q", name)
	}
	ss := append(append([]Sensor{}, t.Sensors...), d.own...)
	if err := checkSensors(ss); err != nil {
		return fmt.Errorf("template %s: %w", name, err)
	}
	d.Sensors, d.Type, d.Group, d.Template = ss, cmp.Or(t.Type, d.baseType), cmp.Or(t.Group, d.baseGroup), name
	return nil
}

// TemplateNames: the templates the device can take, sorted.
func (d *Device) TemplateNames() []string {
	var n []string
	for k := range d.templates {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}
