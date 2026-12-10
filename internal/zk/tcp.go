package zk

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"
)

// maxFrame chặn khung TCP dị dạng (độ dài rác ⇒ cấp phát vô hạn). Lát lớn nhất là MaxChunk + header.
const maxFrame = 1 << 20

// transport là một đường tới máy: gửi một gói ZK, nhận một gói ZK (đã bỏ khung TCP).
type transport interface {
	send(pkt []byte, deadline time.Time) error
	// recv trả gói kế tiếp. desync=true: đã đọc dở một khung (luồng TCP lệch) — kết nối không dùng tiếp được.
	recv(deadline time.Time) (pkt []byte, desync bool, err error)
	// abort đặt hạn chờ về quá khứ để mọi lệnh đang chờ trả ngay (ctx bị huỷ).
	abort()
	close() error
}

type tcpTransport struct {
	conn net.Conn
}

func dialTCP(ctx context.Context, addr string, deadline time.Time) (*tcpTransport, error) {
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return &tcpTransport{conn: conn}, nil
}

func (t *tcpTransport) send(pkt []byte, deadline time.Time) error {
	if err := t.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	_, err := t.conn.Write(FrameTCP(pkt))
	return err
}

func (t *tcpTransport) recv(deadline time.Time) ([]byte, bool, error) {
	if err := t.conn.SetReadDeadline(deadline); err != nil {
		return nil, false, err
	}
	var pre [tcpPrefixSize]byte
	n, err := io.ReadFull(t.conn, pre[:])
	if err != nil {
		return nil, n > 0, err
	}
	size, err := parseTCPPrefix(pre[:])
	if err != nil {
		return nil, true, err
	}
	if size < HeaderSize || size > maxFrame {
		return nil, true, &DeviceError{Msg: fmt.Sprintf("khung TCP độ dài %d không hợp lệ", size)}
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(t.conn, buf); err != nil {
		return nil, true, err
	}
	return buf, false, nil
}

func (t *tcpTransport) abort() { _ = t.conn.SetDeadline(time.Unix(1, 0)) }

func (t *tcpTransport) close() error { return t.conn.Close() }
