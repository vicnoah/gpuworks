//go:build linux

package hub

import (
	"crypto/tls"
	"net"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// tcpLegOf returns a reader of the TCP state of conn, the leader's end of a
// lane another member forwards (TLS over TCP, or TCP), from TCP_INFO. It
// returns nil for a connection that is not TCP underneath; the reader reports
// false when the socket option fails.
//
// tcpi_snd_wnd, the window the peer last advertised, exists from Linux 6.2;
// the kernel copies only as much of struct tcp_info as it has and says how
// much, so on an older kernel the shut-window reading is not known.
func tcpLegOf(conn net.Conn) func() (legReading, bool) {
	if t, ok := conn.(*tls.Conn); ok {
		conn = t.NetConn()
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok || tcp == nil {
		return nil
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return nil
	}
	return func() (legReading, bool) {
		var info unix.TCPInfo
		size := uint32(unsafe.Sizeof(info))
		var errno unix.Errno
		if err := raw.Control(func(fd uintptr) {
			_, _, errno = unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.IPPROTO_TCP, unix.TCP_INFO,
				uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)), 0)
		}); err != nil || errno != 0 {
			return legReading{}, false
		}
		return legFromTCPInfo(&info, size), true
	}
}

// tcpInfoSndWndEnd is how much of struct tcp_info a kernel must copy for
// tcpi_snd_wnd to be in it (Linux 6.2 and later).
var tcpInfoSndWndEnd = uint32(unsafe.Offsetof(unix.TCPInfo{}.Snd_wnd) + unsafe.Sizeof(unix.TCPInfo{}.Snd_wnd))

// legFromTCPInfo reads a TCP_INFO the kernel filled size bytes of. A kernel
// before 6.2 copies less than tcpi_snd_wnd: the window is then not known,
// and a shut window never counts as the peer answering.
func legFromTCPInfo(info *unix.TCPInfo, size uint32) legReading {
	r := legReading{lastAck: time.Duration(info.Last_ack_recv) * time.Millisecond}
	if size >= tcpInfoSndWndEnd {
		r.windowKnown = true
		r.shutAndAnswered = info.Snd_wnd == 0 && info.Probes == 0
	}
	return r
}
