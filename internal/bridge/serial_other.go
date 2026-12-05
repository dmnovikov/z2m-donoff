//go:build !linux

package bridge

import "errors"

func openSerial(path string, baud int, parity string) (line, error) {
	return nil, errors.New("modbus: serial ports are supported on Linux only")
}
