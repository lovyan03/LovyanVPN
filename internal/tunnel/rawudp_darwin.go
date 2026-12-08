package tunnel

/*
#include <arpa/inet.h>
#include <errno.h>
#include <stdint.h>
#include <sys/socket.h>

#cgo noescape ov_udp_recv
#cgo nocallback ov_udp_recv
#cgo noescape ov_udp_send
#cgo nocallback ov_udp_send

static ssize_t ov_udp_recv(int fd, void *data, size_t size, uint32_t *ip, uint16_t *port) {
	struct sockaddr_in from = {0};
	socklen_t addrlen = sizeof(from);
	ssize_t n = recvfrom(fd, data, size, 0, (struct sockaddr *)&from, &addrlen);
	if (n < 0) return -errno;
	if (addrlen != sizeof(from) || from.sin_family != AF_INET) return -EAFNOSUPPORT;
	*ip = ntohl(from.sin_addr.s_addr);
	*port = ntohs(from.sin_port);
	return n;
}

static ssize_t ov_udp_send(int fd, const void *data, size_t size, uint32_t ip, uint16_t port) {
	struct sockaddr_in to = {0};
	to.sin_len = sizeof(to);
	to.sin_family = AF_INET;
	to.sin_addr.s_addr = htonl(ip);
	to.sin_port = htons(port);
	ssize_t n = sendto(fd, data, size, 0, (struct sockaddr *)&to, sizeof(to));
	return n < 0 ? -errno : n;
}
*/
import "C"

import (
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const udpPollInterval = 200 * time.Millisecond

var udpDeadlineEpoch = time.Now()

// rawUDPConn owns an unconnected blocking IPv4 UDP socket. Using the same
// socket for writes preserves the port and lets the engine authenticate
// packets from new addresses during roaming.
type rawUDPConn struct {
	fd    int
	local netip.AddrPort

	fdMu   sync.RWMutex // Prevent closing or reusing the fd while a call is in flight.
	closed atomic.Bool
	readMu sync.Mutex
	wait   time.Duration // SO_RCVTIMEO, under readMu.
	until  atomic.Int64  // Deadline relative to udpDeadlineEpoch. Zero clears it.
}

var _ Conn = (*rawUDPConn)(nil)

// ListenBlockingUDP opens a dedicated UDP socket for the blocking transport.
func ListenBlockingUDP(addr *net.UDPAddr) (*rawUDPConn, error) {
	sa := &unix.SockaddrInet4{Port: addr.Port}
	if len(addr.IP) != 0 {
		ip := addr.IP.To4()
		if ip == nil {
			return nil, unix.EAFNOSUPPORT
		}
		copy(sa.Addr[:], ip)
	}
	// Darwin has no SOCK_CLOEXEC. Synchronize with fork until the fd is marked.
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, unix.IPPROTO_UDP)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	c := &rawUDPConn{fd: fd}
	// Match netpoll mode when the OS caps socket buffers below the request.
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 4<<20)
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SNDBUF, 4<<20)
	if err := unix.Bind(fd, sa); err != nil {
		c.Close()
		return nil, os.NewSyscallError("bind", err)
	}
	if err := c.setWait(udpPollInterval); err != nil {
		c.Close()
		return nil, err
	}
	local, err := unix.Getsockname(fd)
	if err != nil {
		c.Close()
		return nil, os.NewSyscallError("getsockname", err)
	}
	bound := local.(*unix.SockaddrInet4)
	c.local = netip.AddrPortFrom(netip.AddrFrom4(bound.Addr), uint16(bound.Port))
	return c, nil
}

func (c *rawUDPConn) LocalAddr() net.Addr { return net.UDPAddrFromAddrPort(c.local) }

func (c *rawUDPConn) Close() error {
	if c.closed.Swap(true) {
		return net.ErrClosed
	}
	c.fdMu.Lock()
	defer c.fdMu.Unlock()
	return unix.Close(c.fd)
}

func (c *rawUDPConn) SetReadDeadline(t time.Time) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	if t.IsZero() {
		c.until.Store(0)
	} else {
		deadline := int64(t.Sub(udpDeadlineEpoch))
		if deadline == 0 {
			deadline = -1
		}
		c.until.Store(deadline)
	}
	return nil
}

func (c *rawUDPConn) setWait(wait time.Duration) error {
	if wait == c.wait {
		return nil
	}
	tv := unix.NsecToTimeval(wait.Nanoseconds())
	if err := unix.SetsockoptTimeval(c.fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return os.NewSyscallError("setsockopt SO_RCVTIMEO", err)
	}
	c.wait = wait
	return nil
}

func (c *rawUDPConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for {
		if c.closed.Load() {
			return 0, netip.AddrPort{}, net.ErrClosed
		}
		wait := udpPollInterval
		if deadline := c.until.Load(); deadline != 0 {
			elapsed := time.Since(udpDeadlineEpoch)
			if time.Duration(deadline) <= elapsed {
				return 0, netip.AddrPort{}, os.ErrDeadlineExceeded
			}
			remaining := time.Duration(deadline) - elapsed
			// Engine deadlines keep the preconfigured 200 ms timeout.
			// Probe can use shorter waits or span several kernel timeouts.
			if remaining < udpPollInterval {
				wait = (remaining + time.Millisecond - 1).Truncate(time.Millisecond)
			}
		}
		n, from, err := c.recv(b, wait)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		return n, from, err
	}
}

func (c *rawUDPConn) recv(b []byte, wait time.Duration) (int, netip.AddrPort, error) {
	c.fdMu.RLock()
	defer c.fdMu.RUnlock()
	if c.closed.Load() {
		return 0, netip.AddrPort{}, net.ErrClosed
	}
	if err := c.setWait(wait); err != nil {
		return 0, netip.AddrPort{}, err
	}
	var ip C.uint32_t
	var port C.uint16_t
	n := C.ov_udp_recv(C.int(c.fd), unsafe.Pointer(unsafe.SliceData(b)), C.size_t(len(b)), &ip, &port)
	if n < 0 {
		return 0, netip.AddrPort{}, unix.Errno(-n)
	}
	var addr [4]byte
	binary.BigEndian.PutUint32(addr[:], uint32(ip))
	return int(n), netip.AddrPortFrom(netip.AddrFrom4(addr), uint16(port)), nil
}

func (c *rawUDPConn) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	ip := to.Addr().Unmap()
	if !ip.Is4() {
		return 0, unix.EAFNOSUPPORT
	}
	addr := ip.As4()
	c.fdMu.RLock()
	defer c.fdMu.RUnlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	for {
		n := C.ov_udp_send(C.int(c.fd), unsafe.Pointer(unsafe.SliceData(b)), C.size_t(len(b)),
			C.uint32_t(binary.BigEndian.Uint32(addr[:])), C.uint16_t(to.Port()))
		if n >= 0 {
			return int(n), nil
		}
		if err := unix.Errno(-n); err != unix.EINTR {
			return 0, err
		}
	}
}
