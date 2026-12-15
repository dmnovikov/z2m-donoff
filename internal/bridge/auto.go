package bridge

// Devices added by themselves: zigbee2mqtt publishes the list of its devices (bridge/devices, retained, again
// on every change). A device of a model named in some profile ("models"), not in "devices", becomes a donoff
// device <prefix><number> of that profile at once, with no restart. Its name is kept in <state_dir>/auto.json
// (ieee address -> dev_id), so it is the same after a restart and its saved settings stay its own.
// A device removed from zigbee2mqtt is not removed here: it goes offline, its name and settings stay.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	IEEE    string `json:"ieee"`
	Z2M     string `json:"z2m"` // friendly name when added: the topic
	DevID   string `json:"dev_id"`
	Profile string `json:"profile"`
}

// ZDevice: one device of zigbee2mqtt/bridge/devices.
type ZDevice struct {
	IEEE      string `json:"ieee_address"`
	Name      string `json:"friendly_name"`
	Type      string `json:"type"`
	Interview bool   `json:"interview_completed"`
	Def       *struct {
		Model  string `json:"model"`
		Vendor string `json:"vendor"`
	} `json:"definition"`
}

func (c *Config) checkAuto() error {
	for name, p := range c.Profiles {
		if len(p.Models) > 0 && (p.Prefix == "" || !nameRe.MatchString(p.Prefix)) {
			return fmt.Errorf("profile %s: models need a prefix of dev_id", name)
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
func (c *Config) NextDevID(prefix string) string {
	for i := 1; ; i++ {
		id := prefix + strconv.Itoa(i)
		if !c.seen[c.Auto.User+"/"+id] {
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
