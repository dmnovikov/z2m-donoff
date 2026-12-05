//go:build linux

package bridge

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

type serialPort struct{ f *os.File }

func (p *serialPort) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *serialPort) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p *serialPort) Close() error                { return p.f.Close() }

// Flush drops what came before the request (an old late answer, noise).
func (p *serialPort) Flush() error {
	const tcflsh, tciflush = 0x540B, 0
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, p.f.Fd(), tcflsh, tciflush)
	if e != 0 {
		return e
	}
	return nil
}

var baudFlags = map[int]uint32{1200: syscall.B1200, 2400: syscall.B2400, 4800: syscall.B4800, 9600: syscall.B9600,
	19200: syscall.B19200, 38400: syscall.B38400, 57600: syscall.B57600, 115200: syscall.B115200}

// openSerial: raw 8 data bits, 1 stop bit, the parity given; a read returns after 0.1 s without data.
func openSerial(path string, baud int, parity string) (line, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	var t syscall.Termios
	t.Cflag = baudFlags[baud] | syscall.CS8 | syscall.CREAD | syscall.CLOCAL
	switch parity {
	case "E":
		t.Cflag |= syscall.PARENB
	case "O":
		t.Cflag |= syscall.PARENB | syscall.PARODD
	}
	t.Ispeed, t.Ospeed = baudFlags[baud], baudFlags[baud]
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 0, 1
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCSETS, uintptr(unsafe.Pointer(&t))); e != 0 {
		f.Close()
		return nil, fmt.Errorf("%s: set %d %s: %v", path, baud, parity, e)
	}
	return &serialPort{f}, nil
}
