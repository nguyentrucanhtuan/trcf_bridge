package zk

import (
	"context"
	"net"
	"time"
)

// udpTransport dùng socket UDP ĐÃ connect: hệ điều hành chỉ trao gói từ đúng địa chỉ máy (gói lạ bị lọc), và ICMP
// "port unreachable" về thành ECONNREFUSED thay vì để mình ngồi chờ hết hạn.
type udpTransport struct {
	conn net.Conn
	buf  []byte
}

func dialUDP(ctx context.Context, addr string) (*udpTransport, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return nil, err
	}
	return &udpTransport{conn: conn, buf: make([]byte, 65536)}, nil
}

func (u *udpTransport) send(pkt []byte, deadline time.Time) error {
	if err := u.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	_, err := u.conn.Write(pkt)
	return err
}

func (u *udpTransport) recv(deadline time.Time) ([]byte, bool, error) {
	if err := u.conn.SetReadDeadline(deadline); err != nil {
		return nil, false, err
	}
	n, err := u.conn.Read(u.buf)
	if err != nil {
		return nil, false, err
	}
	if n < HeaderSize {
		return nil, false, &DeviceError{Msg: "gói UDP ngắn hơn header ZK"}
	}
	return append([]byte(nil), u.buf[:n]...), false, nil
}

func (u *udpTransport) abort() { _ = u.conn.SetDeadline(time.Unix(1, 0)) }

func (u *udpTransport) close() error { return u.conn.Close() }
