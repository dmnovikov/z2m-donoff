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
	st    *State
	c     mqtt.Client
	topic string // zigbee2mqtt/<device>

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
	if r.Param != "" && r.Set != nil {
		p := r.Param
		time.AfterFunc(ConfirmWait, func() {
			if e := t.st.ParamUnconfirmed(p, time.Now()); e != "" {
				t.pub(Msg{Sub: "out/info", Payload: e})
			}
		})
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

// Run the bridge until ctx is done.
func Run(ctx context.Context, c *Config, fw string) error {
	now := time.Now()
	var ts, zs []*target // all the devices; the zigbee2mqtt ones
	so := options(c.Source, "z2m-donoff-src-"+host())
	so.SetOnConnectHandler(func(cl mqtt.Client) {
		log.Printf("source %s: connected", c.Source.Server)
		for _, t := range zs {
			t.st.SetZ2MDown(false) // bridge/state (retained) says otherwise right away if zigbee2mqtt is off
		}
		cl.Subscribe(c.Base+"/bridge/state", 0, func(_ mqtt.Client, m mqtt.Message) {
			down := BridgeState(m.Payload())
			log.Printf("%s/bridge/state %s", c.Base, m.Payload())
			for _, t := range zs {
				t.st.SetZ2MDown(down)
				go t.round()
			}
		})
		for _, t := range zs {
			t := t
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
	})
	so.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		log.Printf("source: lost: %v", err)
		for _, t := range zs {
			t.st.SetZ2MDown(true)
			go t.round()
		}
	})
	src := mqtt.NewClient(so)

	for i := range c.Devices {
		d := &c.Devices[i]
		t := &target{st: NewState(d, fw, now), topic: c.Base + "/" + d.Z2M}
		if len(d.Relays) > 0 || d.Template != "" { // schedules, the template
			if err := t.st.LoadSchedule(filepath.Join(c.StateDir, d.User+"_"+d.DevID+".json")); err != nil {
				return err
			}
		}
		id := d.ClientID
		if id == "" {
			id = "z2m-donoff-" + d.DevID + "-" + host()
		}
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
		ts = append(ts, t)
		if d.Modbus == nil {
			zs = append(zs, t)
		} else {
			go t.pollModbus(ctx, time.Duration(cmp.Or(d.Poll, c.Interval))*time.Second)
		}
	}
	if len(zs) > 0 {
		src.Connect()
	}

	tick := time.NewTicker(time.Duration(c.Interval) * time.Second)
	defer tick.Stop()
	clock := time.NewTicker(time.Second) // the clock rules (schedule.go)
	defer clock.Stop()
	polled := make([]time.Time, len(ts))
	for i := range polled {
		polled[i] = now
	}
	for {
		select {
		case <-ctx.Done():
			for _, t := range ts {
				t.pub(Msg{Sub: "out/status", Payload: "offline", Retained: true})
				t.c.Disconnect(500)
			}
			src.Disconnect(500)
			return nil
		case n := <-clock.C:
			if !src.IsConnectionOpen() {
				continue
			}
			for _, t := range zs {
				for _, r := range t.st.Tick(n) {
					log.Printf("%s clock rule %v %q %q", t.st.Prefix(), r.Set, r.Info, r.Log)
					go t.send(src, r)
				}
			}
		case n := <-tick.C:
			for i, t := range ts {
				t.round()
				p := time.Duration(t.st.dev.Poll) * time.Second
				if p > 0 && p < LostPoll && t.st.Lost(n) { // a silent device: ask seldom, do not flood zigbee2mqtt
					p = LostPoll
				}
				if g := t.st.GetRequest(); p > 0 && g != nil && n.Sub(polled[i]) >= p && src.IsConnectionOpen() {
					polled[i] = n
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
