package bridge

import (
	"context"
	"log"
	"os"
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

// target is the donoff side of one device: its own connection, because the Last Will
// (out/status = offline) belongs to a connection.
type target struct {
	st *State
	c  mqtt.Client
}

func (t *target) pub(m Msg) {
	tok := t.c.Publish(t.st.Prefix()+m.Sub, 0, m.Retained, m.Payload)
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		log.Printf("%s: publish %s: %v", t.st.Prefix(), m.Sub, tok.Error())
	}
}

func (t *target) round() {
	if !t.c.IsConnectionOpen() {
		return
	}
	for _, m := range t.st.Round(time.Now()) {
		t.pub(m)
	}
}

// Run the bridge until ctx is done.
func Run(ctx context.Context, c *Config, fw string) error {
	now := time.Now()
	var ts []*target
	for i := range c.Devices {
		d := &c.Devices[i]
		t := &target{st: NewState(d, fw, now)}
		id := d.ClientID
		if id == "" {
			id = "z2m-donoff-" + d.DevID + "-" + host()
		}
		o := options(c.Target, id).SetWill(t.st.Prefix()+"out/status", "offline", 0, true)
		o.SetOnConnectHandler(func(cl mqtt.Client) {
			log.Printf("target %s: connected as %s", c.Target.Server, t.st.Prefix())
			cl.Subscribe(t.st.Prefix()+"in/params", 0, func(_ mqtt.Client, m mqtt.Message) {
				in := string(m.Payload())
				a := t.st.Command(in, time.Now())
				log.Printf("%s in/params %q -> %q", t.st.Prefix(), in, a)
				if a != "" {
					go t.pub(Msg{Sub: "out/info", Payload: a})
				}
			})
			go func() {
				t.pub(Msg{Sub: "out/status", Payload: "online", Retained: true})
				t.pub(Msg{Sub: "out/meta", Payload: t.st.Meta(), Retained: true})
				t.round()
			}()
		})
		o.SetConnectionLostHandler(func(_ mqtt.Client, err error) { log.Printf("target %s: lost: %v", t.st.Prefix(), err) })
		t.c = mqtt.NewClient(o)
		t.c.Connect()
		ts = append(ts, t)
	}

	so := options(c.Source, "z2m-donoff-src-"+host())
	so.SetOnConnectHandler(func(cl mqtt.Client) {
		log.Printf("source %s: connected", c.Source.Server)
		for _, t := range ts {
			t := t
			topic := c.Base + "/" + t.st.dev.Z2M
			cl.Subscribe(topic, 0, func(_ mqtt.Client, m mqtt.Message) {
				if m.Retained() { // an old value repeated by the broker is not a fresh reading
					return
				}
				if _, err := t.st.Feed(m.Payload(), time.Now()); err != nil {
					log.Printf("%s: %v", topic, err)
				}
			})
		}
	})
	so.SetConnectionLostHandler(func(_ mqtt.Client, err error) { log.Printf("source: lost: %v", err) })
	src := mqtt.NewClient(so)
	src.Connect()

	tick := time.NewTicker(time.Duration(c.Interval) * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, t := range ts {
				if t.c.IsConnectionOpen() {
					t.pub(Msg{Sub: "out/status", Payload: "offline", Retained: true})
				}
				t.c.Disconnect(500)
			}
			src.Disconnect(500)
			return nil
		case <-tick.C:
			for _, t := range ts {
				t.round()
			}
		}
	}
}
