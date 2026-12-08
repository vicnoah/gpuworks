//go:build linux

package hub

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The shut-window signal depends on how much of struct tcp_info the kernel
// copies, not on the kernel CI runs: with tcpi_snd_wnd copied (Linux 6.2
// and later) a shut window whose last probe was answered counts; with the
// shorter struct of an older kernel (EL8's 4.18, Ubuntu LTS kernels before
// 6.2) it never does, the same bytes in the buffer notwithstanding, so a lane
// whose agent stalls during a push is left to the acknowledgement freshness
// and closed after a timeout, as before (ADR 0110 decision 10.6).
//
//	go test ./internal/server/hub -count=1 -run '^TestTheShutWindowSignalNeedsTheKernelToReportTheWindow$'
func TestTheShutWindowSignalNeedsTheKernelToReportTheWindow(t *testing.T) {
	full := uint32(unsafe.Sizeof(unix.TCPInfo{}))
	beforeWnd := uint32(unsafe.Offsetof(unix.TCPInfo{}.Snd_wnd))
	if beforeWnd >= tcpInfoSndWndEnd || tcpInfoSndWndEnd > full {
		t.Fatalf("struct layout: snd_wnd at %d, ends at %d, struct %d", beforeWnd, tcpInfoSndWndEnd, full)
	}
	shut := unix.TCPInfo{Last_ack_recv: 60_000, Snd_wnd: 0, Probes: 0}
	unanswered := unix.TCPInfo{Last_ack_recv: 60_000, Snd_wnd: 0, Probes: 2}
	open := unix.TCPInfo{Last_ack_recv: 60_000, Snd_wnd: 65535}
	fresh := unix.TCPInfo{Last_ack_recv: 1000, Snd_wnd: 0, Probes: 0}

	for _, tc := range []struct {
		name        string
		info        unix.TCPInfo
		size        uint32
		windowKnown bool
		answering   bool
	}{
		{"6.2+: shut window, probe answered", shut, full, true, true},
		{"6.2+: exactly up to snd_wnd", shut, tcpInfoSndWndEnd, true, true},
		{"6.2+: shut window, probe unanswered", unanswered, full, true, false},
		{"6.2+: open window, stale ack", open, full, true, false},
		{"before 6.2: shut window, probe answered", shut, beforeWnd, false, false},
		{"before 6.2: one byte short of snd_wnd", shut, tcpInfoSndWndEnd - 1, false, false},
		{"before 6.2: a fresh acknowledgement still counts", fresh, beforeWnd, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := tc.info
			r := legFromTCPInfo(&info, tc.size)
			if r.lastAck != time.Duration(tc.info.Last_ack_recv)*time.Millisecond {
				t.Fatalf("lastAck = %s", r.lastAck)
			}
			if r.windowKnown != tc.windowKnown || r.answering() != tc.answering {
				t.Fatalf("windowKnown=%v answering=%v, want %v %v", r.windowKnown, r.answering(), tc.windowKnown, tc.answering)
			}
		})
	}
}
