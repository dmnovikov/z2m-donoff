// z2m-donoff shows zigbee2mqtt devices as donoff devices.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/dmnovikov/z2m-donoff/internal/bridge"
)

var version = "dev"

func main() {
	cfg := flag.String("config", "/etc/z2m-donoff/config.json", "config file")
	check := flag.Bool("check", false, "check the config and exit")
	ver := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *ver {
		fmt.Println(version)
		return
	}
	log.SetFlags(0)
	c, err := bridge.Load(*cfg)
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		for _, d := range c.Devices {
			src := "zigbee2mqtt/" + d.Z2M
			if d.Modbus != nil {
				src = fmt.Sprintf("modbus %s %d 8%s1 unit %d", d.Modbus.Port, d.Modbus.Baud, d.Modbus.Parity, d.Modbus.Unit)
			}
			fmt.Printf("%s -> /%s/%s/ (%d sensors) on %s\n", src, d.User, d.DevID, len(d.Sensors), c.Target.Server)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := bridge.Run(ctx, c, "z2m-donoff "+version); err != nil {
		log.Fatal(err)
	}
}
