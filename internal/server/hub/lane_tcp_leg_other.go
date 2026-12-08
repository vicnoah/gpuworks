//go:build !linux

package hub

import "net"

// tcpLegOf has no TCP_INFO to read outside Linux: a forwarded lane is judged
// on its pings and the bytes it reads alone (ADR 0110 decision 10.6).
func tcpLegOf(net.Conn) func() (legReading, bool) { return nil }
