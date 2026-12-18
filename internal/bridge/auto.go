package bridge

// Devices added by themselves: zigbee2mqtt publishes the list of its devices (bridge/devices, retained, again
// on every change). A device of a model named in some profile ("models"), not in "devices", becomes a donoff
// device <prefix><number> of that profile at once, with no restart. Its name is kept in <state_dir>/auto.json
// (ieee address -> dev_id), so it is the same after a restart and its saved settings stay its own.
// A device removed from zigbee2mqtt is not removed here: it goes offline, its name and settings stay.
//
// A profile with "exposes" makes the sensors of the device from the exposes of its zigbee2mqtt definition,
// by the property and the endpoint, so one firmware with what is connected to it found at its start
// needs no profile of its own for each set of sensors. When the model or the exposes of a device added
// change (other sensors connected, the device rebooted and was interviewed again), the device is made
// again: the same dev_id if the prefix is the same, else a new one of the new prefix; the old one goes offline.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Auto: "auto": {"user": "donoff"} turns it on.
type Auto struct {
	User string `json:"user"` // donoff topic prefix of the devices added
}

// AutoDev: a device added by itself, as kept in auto.json.
type AutoDev struct {
	IEEE    string      `json:"ieee"`
	Z2M     string      `json:"z2m"` // friendly name when added: the topic
	DevID   string      `json:"dev_id"`
	Profile string      `json:"profile"`
	Model   string      `json:"model,omitempty"`   // "" in a file of an older bridge: set when seen
	Exposes []ExposeRef `json:"exposes,omitempty"` // the ones the sensors are made of (profile "exposes")
	// Names: prefix -> dev_id the device had with it. Its model changes with what is connected to it (a
	// meter, NTCs, a DS18B20): back to a kind it was before, it gets that name again; the names stay
	// its own, given to no other device.
	Names map[string]string `json:"names,omitempty"`
}

// ExposeRule: the sensor made of one property of the exposes ("temperature"; with several endpoints
// zigbee2mqtt names it "temperature_10", endpoint "10").
type ExposeRule struct {
	Property  string            `json:"property"`
	Name      string            `json:"name,omitempty"`      // the sensor; an endpoint not in Endpoints gets Name (Name_<endpoint> if taken)
	Endpoints map[string]string `json:"endpoints,omitempty"` // endpoint -> the sensor
	Div       float64           `json:"div,omitempty"`
	Mult      int64             `json:"mult,omitempty"`
	Unit      string            `json:"unit,omitempty"`
	Key       string            `json:"key,omitempty"` // the key in the group JSON of the sensor Name; the others: their name
	SType     int               `json:"s_type,omitempty"`
}

// ExposeRef: one property of the exposes of a device.
type ExposeRef struct {
	Property string `json:"property"`
	Endpoint string `json:"endpoint,omitempty"`
}

// Expose: an expose of a zigbee2mqtt definition (the parts used here).
type Expose struct {
	Property string   `json:"property"`
	Endpoint string   `json:"endpoint"`
	Features []Expose `json:"features"`
}

// ZDef: the definition of a zigbee2mqtt device.
type ZDef struct {
	Model   string   `json:"model"`
	Vendor  string   `json:"vendor"`
	Exposes []Expose `json:"exposes"`
}

// ZDevice: one device of zigbee2mqtt/bridge/devices.
type ZDevice struct {
	IEEE      string `json:"ieee_address"`
	Name      string `json:"friendly_name"`
	Type      string `json:"type"`
	Interview bool   `json:"interview_completed"`
	Def       *ZDef  `json:"definition"`
}

// PrefixOf: the dev_id prefix of a model of the profile.
func (p *Profile) PrefixOf(model string) string {
	if x := p.Prefixes[model]; x != "" {
		return x
	}
	return p.Prefix
}

// rule: the rule of a property of the exposes, nil = not used.
func (p *Profile) rule(r ExposeRef) *ExposeRule {
	base := r.Property
	if r.Endpoint != "" {
		base = strings.TrimSuffix(base, "_"+r.Endpoint)
	}
	for i := range p.Exposes {
		if p.Exposes[i].Property == base {
			return &p.Exposes[i]
		}
	}
	return nil
}

// ExposesOf: the properties of z the profile makes sensors of, in a stable order.
func (p *Profile) ExposesOf(z ZDevice) []ExposeRef {
	if len(p.Exposes) == 0 || z.Def == nil {
		return nil
	}
	var l []ExposeRef
	var walk func([]Expose)
	walk = func(es []Expose) {
		for _, e := range es {
			walk(e.Features)
			r := ExposeRef{Property: e.Property, Endpoint: e.Endpoint}
			if e.Property != "" && p.rule(r) != nil && !slices.Contains(l, r) {
				l = append(l, r)
			}
		}
	}
	walk(z.Def.Exposes)
	sort.SliceStable(l, func(i, j int) bool { // by the rules, then by the endpoint
		ri, rj := p.rule(l[i]), p.rule(l[j])
		if ri != rj {
			return p.ruleIndex(ri) < p.ruleIndex(rj)
		}
		return epLess(l[i].Endpoint, l[j].Endpoint)
	})
	return l
}

func (p *Profile) ruleIndex(r *ExposeRule) int {
	for i := range p.Exposes {
		if &p.Exposes[i] == r {
			return i
		}
	}
	return len(p.Exposes)
}

// epLess: endpoints by number, "" first.
func epLess(a, b string) bool {
	x, _ := strconv.Atoi(a)
	y, _ := strconv.Atoi(b)
	if a == "" || b == "" {
		return a == "" && b != ""
	}
	return x < y
}

// sensorsOf: the sensors of the properties.
func (p *Profile) sensorsOf(refs []ExposeRef) []Sensor {
	var l []Sensor
	taken := map[string]bool{}
	for _, s := range p.Sensors {
		taken[s.Name] = true
	}
	for _, r := range refs {
		rule := p.rule(r)
		if rule == nil {
			continue
		}
		name := rule.Endpoints[r.Endpoint]
		if name == "" {
			name = rule.Name
		}
		if name == "" {
			continue
		}
		if taken[name] {
			if r.Endpoint == "" {
				continue
			}
			name += "_" + r.Endpoint
			if taken[name] {
				continue
			}
		}
		taken[name] = true
		key := name
		if name == rule.Name && rule.Key != "" {
			key = rule.Key
		}
		l = append(l, Sensor{Name: name, Fields: []string{r.Property}, Div: rule.Div, Mult: rule.Mult,
			Unit: rule.Unit, Key: key, SType: rule.SType})
	}
	return l
}

func (c *Config) checkAuto() error {
	for name, p := range c.Profiles {
		for _, m := range p.Models {
			if x := p.PrefixOf(m); x == "" || !nameRe.MatchString(x) {
				return fmt.Errorf("profile %s: model %s needs a prefix of dev_id", name, m)
			}
		}
		for _, r := range p.Exposes {
			if r.Property == "" {
				return fmt.Errorf("profile %s: an expose with no property", name)
			}
		}
	}
	if c.Auto == nil {
		return nil
	}
	if !nameRe.MatchString(c.Auto.User) {
		return fmt.Errorf("auto: user must match %s", nameRe)
	}
	return nil
}

// ProfileOf: the profile naming the model, "" = none (the first by name if several do).
func (c *Config) ProfileOf(model string) string {
	var names []string
	for n := range c.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, m := range c.Profiles[n].Models {
			if m == model {
				return n
			}
		}
	}
	return ""
}

// NextDevID: prefix + the lowest number from 1 not taken by a device of the user.
func (c *Config) NextDevID(prefix string) string { return c.nameFor(nil, -1, prefix) }

// nameFor: the dev_id for device i of autos (-1: a new one) of the kind prefix: the one it had with
// it if free, else prefix + the lowest number from 1 not taken by a device of the user and not kept
// by another device of autos.
func (c *Config) nameFor(autos []AutoDev, i int, prefix string) string {
	taken := func(id string) bool { return c.seen[c.Auto.User+"/"+id] }
	if i >= 0 {
		if id := autos[i].Names[prefix]; id != "" && !taken(id) {
			return id
		}
	}
	kept := map[string]bool{}
	for j, a := range autos {
		if j == i {
			continue
		}
		kept[a.DevID] = true
		for _, id := range a.Names {
			kept[id] = true
		}
	}
	for n := 1; ; n++ {
		id := prefix + strconv.Itoa(n)
		if !taken(id) && !kept[id] {
			return id
		}
	}
}

// AutoDevice makes and checks the device of a. Not safe with another call at the same time.
func (c *Config) AutoDevice(a AutoDev) (*Device, error) {
	if c.Profiles[a.Profile] == nil {
		return nil, fmt.Errorf("auto %s: no profile %q", a.IEEE, a.Profile)
	}
	d := &Device{Z2M: a.Z2M, User: c.Auto.User, DevID: a.DevID, Profile: a.Profile}
	d.Sensors = c.Profiles[a.Profile].sensorsOf(a.Exposes)
	if err := c.checkDevice(-1, d); err != nil {
		return nil, fmt.Errorf("auto %s: %w", a.IEEE, err)
	}
	return d, nil
}

// Known: a device of the config or already added is this zigbee2mqtt device.
func Known(z ZDevice, devs []*Device) bool {
	for _, d := range devs {
		if d.Modbus == nil && (strings.EqualFold(d.Z2M, z.IEEE) || d.Z2M == z.Name) {
			return true
		}
	}
	return false
}

// ParseDevices reads bridge/devices.
func ParseDevices(b []byte) ([]ZDevice, error) {
	var l []ZDevice
	err := json.Unmarshal(b, &l)
	return l, err
}

func autoPath(c *Config) string { return filepath.Join(c.StateDir, "auto.json") }

// LoadAuto: the devices added before; none if there is no file yet.
func LoadAuto(c *Config) ([]AutoDev, error) {
	b, err := os.ReadFile(autoPath(c))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l []AutoDev
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", autoPath(c), err)
	}
	return l, nil
}

// SaveAuto writes the list through a temporary file.
func SaveAuto(c *Config, l []AutoDev) error {
	b, _ := json.MarshalIndent(l, "", "  ")
	tmp := autoPath(c) + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, autoPath(c))
}
