// Package zkfake là máy chấm công GIẢ nói giao thức ZK (TCP + UDP cùng cổng) chạy trong tiến trình — nền test của
// internal/zk và internal/attendancesync, và của cmd/zkfake (đối chiếu chéo với zkteco-js).
//
// Máy giả viết theo cách đọc zkteco-js, nên lỗi đọc giao thức có thể lặp ở cả hai đầu; vá bằng đối chiếu chéo:
// zkteco-js (đã đọc máy ZMM510 thật) phải đọc được máy giả (cmd/zkfake/zkteco-js-check.cjs). Hành vi firmware thật
// ngoài thư viện là việc của story 614.4b.
//
// Máy giả KIỂM gói lệnh nhận được: checksum theo quy tắc của thư viện (VerifyRequest), session khớp CONNECT, khung
// TCP đúng magic. Vi phạm ghi vào Errors() — test đòi rỗng, tức client Go dựng gói giống hệt zkteco-js.
package zkfake

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk"
)

// TCPMode là cách cổng TCP cư xử.
type TCPMode int

// Các chế độ TCP.
const (
	TCPNormal TCPMode = iota // trả lời đúng giao thức
	TCPRefuse                // không lắng nghe: kết nối bị từ chối (ECONNREFUSED)
	TCPSilent                // nhận kết nối, không bao giờ trả lời
	TCPReset                 // nhận kết nối rồi đập RST ngay
)

// UDPMode là cách cổng UDP cư xử.
type UDPMode int

// Các chế độ UDP.
const (
	UDPNormal UDPMode = iota // trả lời đúng giao thức
	UDPSilent                // nhận gói, không trả lời
	UDPOff                   // không lắng nghe
)

// Log là một lượt chấm lưu trên máy. Time là MẶT ĐỒNG HỒ máy: được mã hoá theo các thành phần của Time.Location().
type Log struct {
	UserID string
	Time   time.Time
}

// Config cấu hình máy giả. Giá trị không khai có mặc định hợp lý.
type Config struct {
	TCP TCPMode
	UDP UDPMode

	Serial, DeviceName, Platform, Firmware string
	Users                                  int

	// Mặt đồng hồ máy = time.Now().Add(Skew) đọc theo Loc (múi giờ treo tường ở quán). Loc nil ⇒ UTC.
	Loc  *time.Location
	Skew time.Duration
	// TimeUnsupported: GET_TIME trả CMD_ACK_ERROR (giờ máy không đọc được).
	TimeUnsupported bool

	Logs []Log
	// Direct: trả thẳng CMD_DATA cho DATA_WRRQ (khối nhỏ) thay vì báo cỡ + tải từng lát.
	Direct bool
	// FailReads: bấy nhiêu lần DATA_WRRQ đầu trả CMD_ACK_ERROR.
	FailReads int
	// ReadDelay: ngủ bấy lâu trước khi trả lời DATA_WRRQ (thử hạn đọc).
	ReadDelay time.Duration
	// UDPPacket: cỡ thân mỗi gói CMD_DATA qua UDP (mặc định 1024, như pyzk).
	UDPPacket int
	// Gap: nghỉ giữa các gói của một lát (mặc định 20 ms) — zkteco-js xử lý MỘT khung mỗi sự kiện 'data'.
	Gap time.Duration
	// Port cố định (0 = hệ điều hành chọn cổng rảnh).
	Port int
	// RequireAuth: CMD_CONNECT trả CMD_ACK_UNAUTH (như máy của Coffeetree), lệnh nào tới trước CMD_AUTH đúng khoá 0
	// cũng trả CMD_ACK_UNAUTH. RejectAuth: thêm nữa, CMD_AUTH luôn bị từ chối (máy đặt comm key khác 0).
	RequireAuth bool
	RejectAuth  bool
}

// Device là máy giả đang chạy.
type Device struct {
	cfg  Config
	host string
	port int

	tcp net.Listener
	udp net.PacketConn

	mu        sync.Mutex
	skew      time.Duration
	failReads int
	setTimes  []uint32
	commands  []uint16
	errs      []error
	connects  int
	disabled  int
	conns     map[net.Conn]struct{}
	closed    bool
	wg        sync.WaitGroup
	nextSess  uint16
	udpSess   map[string]uint16
	readCalls int
	authed    map[uint16]bool
}

// Start mở máy giả trên 127.0.0.1 (TCP và UDP CÙNG một cổng, như máy thật).
func Start(cfg Config) (*Device, error) {
	if cfg.Loc == nil {
		cfg.Loc = time.UTC
	}
	if cfg.UDPPacket <= 0 {
		cfg.UDPPacket = 1024
	}
	if cfg.Gap == 0 {
		cfg.Gap = 20 * time.Millisecond
	}
	d := &Device{cfg: cfg, host: "127.0.0.1", skew: cfg.Skew, failReads: cfg.FailReads,
		conns: map[net.Conn]struct{}{}, nextSess: 0x2a31, udpSess: map[string]uint16{}, authed: map[uint16]bool{}}
	var err error
	for range 50 {
		if err = d.listen(); err == nil || cfg.Port != 0 {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	if d.tcp != nil {
		d.wg.Add(1)
		go d.acceptLoop()
	}
	if d.udp != nil {
		d.wg.Add(1)
		go d.udpLoop()
	}
	return d, nil
}

// listen giữ một cổng cho cả TCP lẫn UDP; chế độ "tắt" thì nhả phía đó ra sau khi đã chọn được cổng.
func (d *Device) listen() error {
	lc := net.ListenConfig{}
	tl, err := lc.Listen(context.Background(), "tcp4", net.JoinHostPort(d.host, strconv.Itoa(d.cfg.Port)))
	if err != nil {
		return err
	}
	port := tl.Addr().(*net.TCPAddr).Port
	ul, err := lc.ListenPacket(context.Background(), "udp4", net.JoinHostPort(d.host, strconv.Itoa(port)))
	if err != nil {
		_ = tl.Close()
		return err
	}
	d.port = port
	if d.cfg.TCP == TCPRefuse {
		_ = tl.Close()
	} else {
		d.tcp = tl
	}
	if d.cfg.UDP == UDPOff {
		_ = ul.Close()
	} else {
		d.udp = ul
	}
	return nil
}

// Host là IP máy giả.
func (d *Device) Host() string { return d.host }

// Port là cổng (TCP và UDP).
func (d *Device) Port() int { return d.port }

// Target là zk.Target trỏ vào máy giả.
func (d *Device) Target(timeout int) zk.Target {
	return zk.Target{Host: d.host, Port: d.port, Timeout: timeout}
}

// Close tắt máy giả, đóng mọi kết nối đang mở.
func (d *Device) Close() {
	d.mu.Lock()
	d.closed = true
	for c := range d.conns {
		_ = c.Close()
	}
	d.mu.Unlock()
	if d.tcp != nil {
		_ = d.tcp.Close()
	}
	if d.udp != nil {
		_ = d.udp.Close()
	}
	d.wg.Wait()
}

// SetTimes là các u32 máy nhận qua CMD_SET_TIME.
func (d *Device) SetTimes() []uint32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]uint32(nil), d.setTimes...)
}

// Commands là các lệnh đã nhận, theo thứ tự.
func (d *Device) Commands() []uint16 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]uint16(nil), d.commands...)
}

// Errors là các vi phạm giao thức của phía client (checksum, session, khung).
func (d *Device) Errors() []error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]error(nil), d.errs...)
}

// Connects là số lần bắt tay CMD_CONNECT.
func (d *Device) Connects() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.connects
}

// ReadCalls là số lần DATA_WRRQ (kể cả lần trả lỗi).
func (d *Device) ReadCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.readCalls
}

// Disabled là số lần khoá bàn phím chưa được mở lại (phải về 0 sau mỗi lượt đọc).
func (d *Device) Disabled() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.disabled
}

// SetLogs thay log trên máy.
func (d *Device) SetLogs(logs []Log) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cfg.Logs = append([]Log(nil), logs...)
}

// SetFailReads đặt lại số lần đọc lỗi kế tiếp.
func (d *Device) SetFailReads(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failReads = n
}

// Clock là mặt đồng hồ máy lúc này.
func (d *Device) Clock() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Add(d.skew).In(d.cfg.Loc)
}

func (d *Device) record(cmd uint16) {
	d.mu.Lock()
	d.commands = append(d.commands, cmd)
	d.mu.Unlock()
}

func (d *Device) fault(format string, args ...any) {
	d.mu.Lock()
	d.errs = append(d.errs, fmt.Errorf(format, args...))
	d.mu.Unlock()
}

func (d *Device) acceptLoop() {
	defer d.wg.Done()
	for {
		c, err := d.tcp.Accept()
		if err != nil {
			return
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			_ = c.Close()
			return
		}
		d.conns[c] = struct{}{}
		d.mu.Unlock()
		d.wg.Add(1)
		go d.serveTCP(c)
	}
}

func (d *Device) dropConn(c net.Conn) {
	d.mu.Lock()
	delete(d.conns, c)
	d.mu.Unlock()
	_ = c.Close()
}

// tcpWriter gửi gói trả lời đã đóng khung TCP.
type tcpWriter struct{ c net.Conn }

func (w tcpWriter) write(pkt []byte) error {
	_, err := w.c.Write(zk.FrameTCP(pkt))
	return err
}

func (d *Device) serveTCP(c net.Conn) {
	defer d.wg.Done()
	defer d.dropConn(c)
	switch d.cfg.TCP {
	case TCPReset:
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		return
	case TCPSilent:
		_, _ = io.Copy(io.Discard, c)
		return
	}
	var session uint16
	w := tcpWriter{c: c}
	for {
		var pre [zk.TCPPrefixSize]byte
		if _, err := io.ReadFull(c, pre[:]); err != nil {
			return
		}
		n, err := zk.ParseTCPPrefix(pre[:])
		if err != nil || n < zk.HeaderSize || n > 1<<20 {
			d.fault("khung TCP sai: %x", pre)
			return
		}
		pkt := make([]byte, n)
		if _, err := io.ReadFull(c, pkt); err != nil {
			return
		}
		if !d.handle(pkt, &session, w.write, false) {
			return
		}
	}
}

func (d *Device) udpLoop() {
	defer d.wg.Done()
	buf := make([]byte, 65536)
	for {
		n, addr, err := d.udp.ReadFrom(buf)
		if err != nil {
			return
		}
		if d.cfg.UDP == UDPSilent {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		key := addr.String()
		d.mu.Lock()
		session := d.udpSess[key]
		d.mu.Unlock()
		write := func(p []byte) error {
			_, err := d.udp.WriteTo(p, addr)
			return err
		}
		if n < zk.HeaderSize {
			d.fault("gói UDP ngắn %d byte", n)
			continue
		}
		d.handle(pkt, &session, write, true)
		d.mu.Lock()
		d.udpSess[key] = session
		d.mu.Unlock()
	}
}

// handle xử lý một gói lệnh; false = đóng kết nối (CMD_EXIT).
func (d *Device) handle(pkt []byte, session *uint16, write func([]byte) error, udp bool) bool {
	h, data, _ := zk.ParsePacket(pkt)
	d.record(h.Cmd)
	if err := zk.VerifyRequest(pkt); err != nil {
		d.fault("%v", err)
	}
	reply := func(cmd uint16, payload []byte) {
		_ = write(zk.BuildReply(cmd, *session, h.Reply, payload))
	}
	if h.Cmd != zk.CmdConnect && h.Session != *session {
		d.fault("lệnh %d mang session %d, đúng phải %d", h.Cmd, h.Session, *session)
	}
	if d.cfg.RequireAuth && h.Cmd != zk.CmdConnect && h.Cmd != zk.CmdAuth && h.Cmd != zk.CmdExit {
		d.mu.Lock()
		ok := d.authed[*session]
		d.mu.Unlock()
		if !ok {
			reply(zk.CmdAckUnauth, nil)
			return true
		}
	}
	switch h.Cmd {
	case zk.CmdConnect:
		if h.Session != 0 || h.Reply != 1 {
			d.fault("CMD_CONNECT phải mang session 0 / reply 1, có %d / %d", h.Session, h.Reply)
		}
		d.mu.Lock()
		d.connects++
		d.nextSess++
		*session = d.nextSess
		d.mu.Unlock()
		if d.cfg.RequireAuth {
			reply(zk.CmdAckUnauth, nil)
			break
		}
		reply(zk.CmdAckOK, nil)
	case zk.CmdAuth:
		if !d.cfg.RequireAuth {
			d.fault("CMD_AUTH gửi tới máy không đòi xác thực")
		}
		if want := zk.MakeCommKey(0, *session); string(data) != string(want) {
			d.fault("CMD_AUTH khoá %x, đúng phải %x", data, want)
		}
		if d.cfg.RejectAuth {
			reply(zk.CmdAckUnauth, nil)
			break
		}
		d.mu.Lock()
		d.authed[*session] = true
		d.mu.Unlock()
		reply(zk.CmdAckOK, nil)
	case zk.CmdExit:
		reply(zk.CmdAckOK, nil)
		return udp // TCP: đóng; UDP: không có kết nối để đóng
	case zk.CmdGetFreeSizes:
		p := make([]byte, 80)
		d.mu.Lock()
		users, logs := d.cfg.Users, len(d.cfg.Logs)
		d.mu.Unlock()
		binary.LittleEndian.PutUint32(p[16:], uint32(users)) //nolint:gosec // máy giả, số nhỏ
		binary.LittleEndian.PutUint32(p[32:], uint32(logs))  //nolint:gosec // máy giả, số nhỏ
		binary.LittleEndian.PutUint32(p[64:], 100000)
		reply(zk.CmdAckOK, p)
	case zk.CmdOptionsRRQ:
		kw := string(data)
		val, ok := map[string]string{
			"~SerialNumber": d.cfg.Serial,
			"~DeviceName":   d.cfg.DeviceName,
			"~Platform":     d.cfg.Platform,
		}[kw]
		if !ok {
			reply(zk.CmdAckError, nil)
			break
		}
		reply(zk.CmdAckOK, []byte(kw+"="+val+"\x00"))
	case zk.CmdGetVersion:
		reply(zk.CmdAckOK, []byte(d.cfg.Firmware+"\x00"))
	case zk.CmdGetTime:
		if d.cfg.TimeUnsupported {
			reply(zk.CmdAckError, nil)
			break
		}
		p := make([]byte, 4)
		binary.LittleEndian.PutUint32(p, zk.EncodeTime(d.Clock()))
		reply(zk.CmdAckOK, p)
	case zk.CmdSetTime:
		if len(data) != 32 {
			d.fault("CMD_SET_TIME thân %d byte, đúng phải 32", len(data))
		}
		if len(data) >= 4 {
			v := binary.LittleEndian.Uint32(data)
			d.mu.Lock()
			d.setTimes = append(d.setTimes, v)
			d.skew = time.Until(zk.DecodeTime(v, d.cfg.Loc))
			d.mu.Unlock()
		}
		reply(zk.CmdAckOK, nil)
	case zk.CmdDisableDevice:
		d.mu.Lock()
		d.disabled++
		d.mu.Unlock()
		reply(zk.CmdAckOK, nil)
	case zk.CmdEnableDevice:
		d.mu.Lock()
		if d.disabled > 0 {
			d.disabled--
		}
		d.mu.Unlock()
		reply(zk.CmdAckOK, nil)
	case zk.CmdFreeData:
		reply(zk.CmdAckOK, nil)
	case zk.CmdDataWRRQ:
		d.readAttendance(data, reply, udp)
	case zk.CmdDataRdy:
		d.sendChunk(data, reply, udp)
	default:
		reply(zk.CmdAckUnknown, nil)
	}
	return true
}

// logData là khối log thô: u32 tổng cỡ bản ghi + các bản ghi 40 byte (TCP) / 16 byte (UDP).
func (d *Device) logData(udp bool) []byte {
	d.mu.Lock()
	logs := append([]Log(nil), d.cfg.Logs...)
	d.mu.Unlock()
	var recs []byte
	for i, l := range logs {
		if udp {
			uid, _ := strconv.Atoi(l.UserID)
			recs = append(recs, zk.EncodeRecordUDP(uint16(uid), l.Time)...) //nolint:gosec // mã máy giả nhỏ
		} else {
			recs = append(recs, zk.EncodeRecordTCP(uint16(i+1), l.UserID, l.Time)...) //nolint:gosec // máy giả
		}
	}
	out := make([]byte, 4, 4+len(recs))
	binary.LittleEndian.PutUint32(out, uint32(len(recs))) //nolint:gosec // máy giả
	return append(out, recs...)
}

func (d *Device) readAttendance(req []byte, reply func(uint16, []byte), udp bool) {
	d.mu.Lock()
	d.readCalls++
	fail := d.failReads > 0
	if fail {
		d.failReads--
	}
	d.mu.Unlock()
	if len(req) < 2 || req[0] != 0x01 || req[1] != 0x0d {
		d.fault("DATA_WRRQ không phải yêu cầu log chấm công: %x", req)
	}
	if d.cfg.ReadDelay > 0 {
		time.Sleep(d.cfg.ReadDelay)
	}
	if fail {
		reply(zk.CmdAckError, nil)
		return
	}
	data := d.logData(udp)
	if d.cfg.Direct {
		reply(zk.CmdData, data)
		return
	}
	p := make([]byte, 9)
	binary.LittleEndian.PutUint32(p[1:], uint32(len(data))) //nolint:gosec // máy giả
	reply(zk.CmdAckOK, p)
}

func (d *Device) sendChunk(req []byte, reply func(uint16, []byte), udp bool) {
	if len(req) != 8 {
		d.fault("DATA_RDY thân %d byte, đúng phải 8", len(req))
		reply(zk.CmdAckError, nil)
		return
	}
	start := int(binary.LittleEndian.Uint32(req[0:]))
	size := int(binary.LittleEndian.Uint32(req[4:]))
	data := d.logData(udp)
	if start+size > len(data) || size > zk.MaxChunk {
		d.fault("DATA_RDY đòi [%d,+%d) ngoài %d byte", start, size, len(data))
		reply(zk.CmdAckError, nil)
		return
	}
	chunk := data[start : start+size]
	prep := make([]byte, 8)
	binary.LittleEndian.PutUint32(prep, uint32(size)) //nolint:gosec // ≤ MaxChunk
	reply(zk.CmdPrepareData, prep)
	time.Sleep(d.cfg.Gap)
	if udp {
		for len(chunk) > 0 {
			n := min(d.cfg.UDPPacket, len(chunk))
			reply(zk.CmdData, chunk[:n])
			chunk = chunk[n:]
		}
	} else {
		reply(zk.CmdData, chunk)
	}
	time.Sleep(d.cfg.Gap)
	reply(zk.CmdAckOK, nil)
}
