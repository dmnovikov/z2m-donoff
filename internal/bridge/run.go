package bridge

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

func options(b Broker, id string) *mqtt.ClientOptions {
	o := mqtt.NewClientOptions().AddBroker(b.Server).SetClientID(id).
		SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(5 * time.Second).
		SetMaxReconnectInterval(30 * time.Second).SetKeepAlive(30 * time.Second).SetCleanSession(true)
	if b.User != "" {
		o.SetUsername(b.User).SetPassword(b.password)
	}
	return o
}

func host() string {
	h, _ := os.Hostname()
	return h
}

func wait(tok mqtt.Token, what string) {
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		log.Printf("%s: %v", what, tok.Error())
	}
}

// target is the donoff side of one device: its own connection, because the Last Will
// (out/status = offline) belongs to a connection.
type target struct {
	st     *State
	c      mqtt.Client
	topic  string    // zigbee2mqtt/<device>
	polled time.Time // the last /get (the main loop only)

	mu     sync.Mutex
	remote []string // the rsensor topics subscribed to
}

// resub follows rsensor: the topics of the other device on the donoff broker, and out/meta with
// temp_remote. force: subscribe again (a new connection).
func (t *target) resub(force bool) {
	want := t.st.RemoteTopics()
	t.mu.Lock()
	defer t.mu.Unlock()
	if !force && slices.Equal(want, t.remote) {
		return
	}
	if len(t.remote) > 0 && !force {
		wait(t.c.Unsubscribe(t.remote...), "unsubscribe "+strings.Join(t.remote, " "))
	}
	for _, tp := range want {
		wait(t.c.Subscribe(tp, 0, func(_ mqtt.Client, m mqtt.Message) {
			t.st.FeedRemote(m.Topic(), m.Payload(), time.Now())
		}), "subscribe "+tp)
	}
	if !force {
		t.pub(Msg{Sub: "out/meta", Payload: t.st.Meta(), Retained: true})
	}
	t.remote = want
}

func (t *target) pub(m Msg) {
	if !t.c.IsConnectionOpen() {
		return
	}
	wait(t.c.Publish(t.st.Prefix()+m.Sub, 0, m.Retained, m.Payload), t.st.Prefix()+m.Sub)
}

func (t *target) round() {
	for _, m := range t.st.Round(time.Now()) {
		t.pub(m)
	}
}

// send carries out a Reply: the answer, the /set to zigbee2mqtt and the confirmation check.
func (t *target) send(src mqtt.Client, r Reply) {
	if r.Info != "" {
		t.pub(Msg{Sub: "out/info", Payload: r.Info})
	}
	if r.Log != "" {
		t.pub(Msg{Sub: "out/log", Payload: r.Log})
	}
	if r.Set != nil {
		zpub(src, t.topic+"/set", r.Set)
	}
	if r.Relay >= 0 && r.Set != nil {
		i := r.Relay
		time.AfterFunc(ConfirmWait, func() {
			if e := t.st.Unconfirmed(i, time.Now()); e != "" {
				t.pub(Msg{Sub: "out/info", Payload: e})
			}
		})
	}
}

// zpub publishes a JSON payload to zigbee2mqtt/<device>/<sub> (set, get).
func zpub(src mqtt.Client, topic string, v map[string]any) {
	b, _ := json.Marshal(v)
	log.Printf("%s %s", topic, b)
	wait(src.Publish(topic, 0, false, b), topic)
}

// runner: the devices of a running bridge. Devices are added while it runs ("auto"), so the lists
// are behind mu; the callbacks of the brokers take a copy.
type runner struct {
	c   *Config
	fw  string
	ctx context.Context
	src mqtt.Client

	autoMu  sync.Mutex // one bridge/devices at a time
	mu      sync.Mutex
	ts, zs  []*target // all the devices; the zigbee2mqtt ones
	devs    []*Device // of the config and added: what Known looks at
	autos   []AutoDev // in auto.json
	unknown map[string]bool
}

func (b *runner) all() []*target {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ts)
}

func (b *runner) zigbee() []*target {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.zs)
}

// zsub: the zigbee2mqtt topics of one device on the source broker.
func (b *runner) zsub(cl mqtt.Client, t *target) {
	cl.Subscribe(t.topic, 0, func(_ mqtt.Client, m mqtt.Message) {
		if m.Retained() { // an old value repeated by the broker is not a fresh reading
			return
		}
		_, changed, err := t.st.Feed(m.Payload(), time.Now())
		if err != nil {
			log.Printf("%s: %v", t.topic, err)
		}
		if len(changed) > 0 {
			go func() { // in order: out/relays first, then the out/info answer
				relay := false
				for _, ch := range changed {
					t.pub(ch)
					relay = relay || strings.HasPrefix(ch.Sub, "out/relays/")
				}
				if relay { // with the sensors at once: the panel shows the values the relay switched on
					t.round()
				}
			}()
		}
	})
	cl.Subscribe(t.topic+"/availability", 0, func(_ mqtt.Client, m mqtt.Message) {
		t.st.FeedAvailability(m.Payload()) // retained too: it is the state now
		go t.round()
	})
	if g := t.st.GetRequest(); g != nil {
		go zpub(cl, t.topic+"/get", g) // the state now, not at the next change
	}
}

// add starts one device: its donoff connection, its zigbee2mqtt topics or its Modbus polling.
func (b *runner) add(d *Device, now time.Time) error {
	c := b.c
	t := &target{st: NewState(d, b.fw, now), topic: c.Base + "/" + d.Z2M, polled: now}
	if len(d.Relays) > 0 || d.Template != "" { // schedules, the template
		if err := t.st.LoadSchedule(filepath.Join(c.StateDir, d.User+"_"+d.DevID+".json")); err != nil {
			return err
		}
	}
	id := d.ClientID
	if id == "" {
		id = "z2m-donoff-" + d.DevID + "-" + host()
	}
	src := b.src
	o := options(c.Target, id).SetWill(t.st.Prefix()+"out/status", "offline", 0, true)
	o.SetOnConnectHandler(func(cl mqtt.Client) {
		log.Printf("target %s: connected as %s", c.Target.Server, t.st.Prefix())
		cl.Subscribe(t.st.Prefix()+"in/params", 0, func(_ mqtt.Client, m mqtt.Message) {
			in := string(m.Payload())
			r := t.st.Command(in, time.Now())
			log.Printf("%s in/params %q -> %q %v", t.st.Prefix(), in, r.Info, r.Set)
			go func() {
				t.send(src, r)
				if r.Meta {
					t.pub(Msg{Sub: "out/meta", Payload: t.st.Meta(), Retained: true})
				}
				t.resub(false)
			}()
		})
		go func() {
			t.resub(true)
			st := t.st.Status(time.Now())
			t.pub(Msg{Sub: "out/status", Payload: st, Retained: true})
			t.st.StatusSent(st)
			t.pub(Msg{Sub: "out/meta", Payload: t.st.Meta(), Retained: true})
			t.round()
		}()
	})
	o.SetConnectionLostHandler(func(_ mqtt.Client, err error) { log.Printf("target %s: lost: %v", t.st.Prefix(), err) })
	t.c = mqtt.NewClient(o)
	t.c.Connect()
	b.mu.Lock()
	b.ts = append(b.ts, t)
	if !slices.Contains(b.devs, d) {
		b.devs = append(b.devs, d)
	}
	if d.Modbus == nil {
		b.zs = append(b.zs, t)
	}
	b.mu.Unlock()
	if d.Modbus != nil {
		go t.pollModbus(b.ctx, time.Duration(cmp.Or(d.Poll, c.Interval))*time.Second)
	} else if src.IsConnected() {
		b.zsub(src, t) // added while running: the source is connected already
	}
	return nil
}

// devices: zigbee2mqtt/bridge/devices. A device of a model of a profile, not known, is added.
func (b *runner) devices(payload []byte) {
	l, err := ParseDevices(payload)
	if err != nil {
		log.Printf("%s/bridge/devices: %v", b.c.Base, err)
		return
	}
	b.autoMu.Lock() // one list at a time: two lists in a row must not add a device twice
	defer b.autoMu.Unlock()
	for _, z := range l {
		d := b.pick(z)
		if d == nil {
			continue
		}
		if err := b.add(d, time.Now()); err != nil {
			log.Printf("auto: %v", err)
		}
	}
}

// pick: the device to add for z, nil = none (known, no profile, not ready). Keeps it in auto.json.
func (b *runner) pick(z ZDevice) *Device {
	if z.Type == "Coordinator" || !z.Interview || z.Def == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, a := range b.autos {
		if strings.EqualFold(a.IEEE, z.IEEE) {
			if a.Z2M != z.Name { // renamed in zigbee2mqtt: the topic is new, the device the same
				log.Printf("auto: %s renamed %s -> %s in zigbee2mqtt: restart the bridge to follow it", a.IEEE, a.Z2M, z.Name)
				b.autos[i].Z2M = z.Name
				if err := SaveAuto(b.c, b.autos); err != nil {
					log.Printf("auto: %v", err)
				}
			}
			return nil
		}
	}
	if Known(z, b.devs) {
		return nil
	}
	prof := b.c.ProfileOf(z.Def.Model)
	if prof == "" {
		if !b.unknown[z.IEEE] {
			b.unknown[z.IEEE] = true
			log.Printf("auto: %s %s %s: no profile names this model", z.Name, z.Def.Vendor, z.Def.Model)
		}
		return nil
	}
	a := AutoDev{IEEE: z.IEEE, Z2M: z.Name, DevID: b.c.NextDevID(b.c.Profiles[prof].Prefix), Profile: prof}
	d, err := b.c.AutoDevice(a)
	if err != nil {
		log.Printf("auto: %v", err)
		return nil
	}
	b.autos = append(b.autos, a)
	b.devs = append(b.devs, d) // known at once, before add
	if err := SaveAuto(b.c, b.autos); err != nil {
		log.Printf("auto: %v", err)
	}
	log.Printf("auto: %s %s %s -> /%s/%s/ (profile %s)", z.Name, z.Def.Vendor, z.Def.Model, d.User, d.DevID, prof)
	return d
}

// Run the bridge until ctx is done.
func Run(ctx context.Context, c *Config, fw string) error {
	now := time.Now()
	b := &runner{c: c, fw: fw, ctx: ctx, unknown: map[string]bool{}}
	so := options(c.Source, "z2m-donoff-src-"+host())
	so.SetOnConnectHandler(func(cl mqtt.Client) {
		log.Printf("source %s: connected", c.Source.Server)
		for _, t := range b.zigbee() {
			t.st.SetZ2MDown(false) // bridge/state (retained) says otherwise right away if zigbee2mqtt is off
		}
		cl.Subscribe(c.Base+"/bridge/state", 0, func(_ mqtt.Client, m mqtt.Message) {
			down := BridgeState(m.Payload())
			log.Printf("%s/bridge/state %s", c.Base, m.Payload())
			for _, t := range b.zigbee() {
				t.st.SetZ2MDown(down)
				go t.round()
			}
		})
		for _, t := range b.zigbee() {
			b.zsub(cl, t)
		}
		if c.Auto != nil {
			cl.Subscribe(c.Base+"/bridge/devices", 0, func(_ mqtt.Client, m mqtt.Message) {
				go b.devices(m.Payload()) // not in the callback: add subscribes, and waits
			})
		}
	})
	so.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		log.Printf("source: lost: %v", err)
		for _, t := range b.zigbee() {
			t.st.SetZ2MDown(true)
			go t.round()
		}
	})
	b.src = mqtt.NewClient(so)
	src := b.src

	for i := range c.Devices {
		if err := b.add(&c.Devices[i], now); err != nil {
			return err
		}
	}
	if c.Auto != nil {
		l, err := LoadAuto(c)
		if err != nil {
			return err
		}
		for _, a := range l {
			if Known(ZDevice{IEEE: a.IEEE, Name: a.Z2M}, b.devs) { // moved to "devices" by hand
				log.Printf("auto: %s /%s/: in devices now, the one of auto.json is skipped", a.IEEE, a.DevID)
				b.autos = append(b.autos, a)
				continue
			}
			d, err := c.AutoDevice(a)
			if err != nil {
				log.Printf("auto: %v", err) // its profile is gone: skip it, keep it in the file
				b.autos = append(b.autos, a)
				continue
			}
			b.autos = append(b.autos, a)
			if err := b.add(d, now); err != nil {
				return err
			}
		}
	}
	if len(b.zigbee()) > 0 || c.Auto != nil {
		src.Connect()
	}

	tick := time.NewTicker(time.Duration(c.Interval) * time.Second)
	defer tick.Stop()
	clock := time.NewTicker(time.Second) // the clock rules (schedule.go)
	defer clock.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, t := range b.all() {
				t.pub(Msg{Sub: "out/status", Payload: "offline", Retained: true})
				t.c.Disconnect(500)
			}
			src.Disconnect(500)
			return nil
		case n := <-clock.C:
			if !src.IsConnectionOpen() {
				continue
			}
			for _, t := range b.zigbee() {
				for _, r := range t.st.Tick(n) {
					log.Printf("%s clock rule %v %q %q", t.st.Prefix(), r.Set, r.Info, r.Log)
					go t.send(src, r)
				}
			}
		case n := <-tick.C:
			for _, t := range b.all() {
				t.round()
				p := time.Duration(t.st.dev.Poll) * time.Second
				if p > 0 && p < LostPoll && t.st.Lost(n) { // a silent device: ask seldom, do not flood zigbee2mqtt
					p = LostPoll
				}
				if g := t.st.GetRequest(); p > 0 && g != nil && n.Sub(t.polled) >= p && src.IsConnectionOpen() {
					t.polled = n
					zpub(src, t.topic+"/get", g)
				}
			}
		}
	}
}

// pollModbus polls a Modbus device every p and feeds its registers, as a zigbee2mqtt message would.
// A failed poll feeds nothing: the device goes lost after Stale seconds, as a silent zigbee device.
func (t *target) pollModbus(ctx context.Context, p time.Duration) {
	m := *t.st.dev.Modbus
	tick := time.NewTicker(p)
	defer tick.Stop()
	lastErr := ""
	for {
		var err error
		if b, e := getBus(m); e != nil {
			err = e
		} else if payload, e := b.poll(m); e != nil {
			err = e
		} else if _, _, e := t.st.Feed(payload, time.Now()); e != nil {
			err = e
		}
		if s := fmt.Sprint(err); err != nil && s != lastErr {
			log.Printf("%s modbus %s: %v", t.st.Prefix(), m.Port, err)
			lastErr = s
		} else if err == nil && lastErr != "" {
			log.Printf("%s modbus %s: ok again", t.st.Prefix(), m.Port)
			lastErr = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
