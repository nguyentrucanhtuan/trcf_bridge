package zk

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Target là địa chỉ + cấu hình một máy (các cột của `attendance_devices`).
type Target struct {
	Host     string
	Port     int
	Timeout  int    // giây (cột `timeout`)
	Password string // khoá liên lạc (comm key) — xem HasCommKey
}

// Wait là hạn chờ bắt tay / từng lệnh: `Math.max(1, target.timeout || 30)` giây của NestJS.
func (t Target) Wait() time.Duration {
	s := t.Timeout
	if s == 0 {
		s = 30
	}
	// Cột `timeout` nhận tới MaxInt32 giây: kẹp để hạn chờ (và ReadWait = ×10) có trần thật, không tràn int64.
	s = min(max(s, 1), maxWaitSecs)
	return time.Duration(s) * time.Second
}

// ReadWait là hạn đọc log: rộng hơn hạn bắt tay (máy dùng lâu chứa vài chục nghìn lượt) nhưng vẫn PHẢI có hạn, không
// thì một phiên hỏng giữ máy khoá bàn phím mãi — `max(60 s, timeout × 10 s)`.
func (t Target) ReadWait() time.Duration {
	return max(60*time.Second, t.Wait()*10)
}

// Addr là "host:port" (dạng in ra trong câu chẩn đoán).
func (t Target) Addr() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

// HasCommKey: máy đặt khoá liên lạc khác 0 — `password` cắt khoảng trắng (kiểu JS trim) khác rỗng và khác "0".
func HasCommKey(password string) bool {
	pw := jsTrim(password)
	return pw != "" && pw != "0"
}

// Hạn chờ cố định của thư viện cho CONNECT/EXIT (writeMessage `connect ? 2000 : timeout`) và của NestJS khi ngắt.
const (
	connectWait = 2 * time.Second
	closeWait   = 2 * time.Second
	// ackGrace: chờ CMD_ACK_OK đuôi sau khi nhận đủ một lát. Máy gửi ngay sau dữ liệu; không tới trong hạn này thì vẫn
	// dùng lát đã đủ (ACK trễ bị bỏ qua ở lát sau — xem readChunk).
	ackGrace = 2 * time.Second
	// maxData chặn tổng cỡ log máy khai (≈ 1,6 triệu lượt 40 byte) — số rác không được cấp phát vô hạn.
	maxData = 64 << 20
)

// Câu hết giờ của thư viện (mã zkteco-js) — lộ ra ở câu dự phòng / setTimeFailed như bản NestJS.
const (
	libTimeoutWrite   = "TIMEOUT_ON_WRITING_MESSAGE"
	libTimeoutRequest = "TIMEOUT_IN_RECEIVING_RESPONSE_AFTER_REQUESTING_DATA"
	libTimeoutPacket  = "TIMEOUT WHEN RECEIVING PACKET"
)

// Nhãn hạn chờ (withDeadline của NestJS) — câu "<nhãn> quá Ns (timed out)".
const (
	whatConnect    = "Kết nối tới máy"
	whatConnectUDP = "Kết nối UDP tới máy"
	whatRead       = "Đọc log chấm công"
	whatSetTime    = "Chỉnh giờ máy"
	whatClose      = "Ngắt kết nối"
)

// budget là hạn chờ bao cả một thao tác (bắt tay, đọc log, chỉnh giờ) — trên hạn từng lệnh.
type budget struct {
	until time.Time
	what  string
	secs  int
}

func newBudget(d time.Duration, what string) budget {
	return budget{until: time.Now().Add(d), what: what, secs: int(math.Round(d.Seconds()))}
}

// Client là một kết nối đã bắt tay (CMD_CONNECT) tới máy. Không an toàn cho nhiều goroutine. Luôn Close.
type Client struct {
	tr        transport
	transport string // "TCP" | "UDP"
	session   uint16
	reply     uint16
	wait      time.Duration
	readWait  time.Duration
	broken    error
}

// Transport là đường đã bắt tay được ("TCP" hoặc "UDP").
func (c *Client) Transport() string { return c.transport }

// Dial bắt tay với máy: TCP trước; TCP bị TỪ CHỐI (có máy, không mở cổng TCP) thì thử UDP với hạn chờ mới. TCP hết giờ
// thì KHÔNG thử UDP — chẳng ai trả lời, thử thêm chỉ làm người bấm nút chờ gấp đôi (NestJS `open`). Thất bại ⇒
// *ConnectError mang từng lượt thử. Máy có comm key ⇒ ErrCommKey, không mở kết nối nào.
func Dial(ctx context.Context, t Target) (*Client, error) {
	if HasCommKey(t.Password) {
		return nil, ErrCommKey
	}
	addr := t.Addr()
	c, err := dialAndConnect(ctx, t, "TCP", addr, newBudget(t.Wait(), whatConnect))
	if err == nil {
		return c, nil
	}
	attempts := []Attempt{{Transport: "TCP", Err: err}}
	if Code(err) == CodeRefused && ctx.Err() == nil {
		c, err = dialAndConnect(ctx, t, "UDP", addr, newBudget(t.Wait(), whatConnectUDP))
		if err == nil {
			return c, nil
		}
		attempts = append(attempts, Attempt{Transport: "UDP", Err: err})
	}
	return nil, &ConnectError{Attempts: attempts}
}

func dialAndConnect(ctx context.Context, t Target, kind, addr string, b budget) (*Client, error) {
	var tr transport
	if kind == "TCP" {
		tt, err := dialTCP(ctx, addr, b.until)
		if err != nil {
			if ctx.Err() == nil && Code(err) == CodeTimedOut {
				return nil, &TimeoutError{What: b.what, Secs: b.secs}
			}
			return nil, err
		}
		tr = tt
	} else {
		ut, err := dialUDP(ctx, addr)
		if err != nil {
			return nil, err
		}
		tr = ut
	}
	c := &Client{tr: tr, transport: kind, wait: t.Wait(), readWait: t.ReadWait()}
	if err := c.handshake(ctx, b); err != nil {
		_ = tr.close()
		return nil, err
	}
	return c, nil
}

// handshake gửi CMD_CONNECT. Máy trả CMD_ACK_UNAUTH (có máy trả vậy dù không đặt comm key) ⇒ giữ session đó và gửi
// CMD_AUTH khoá 0, như pyzk; zkteco-js bỏ qua mã trả lời nên NestJS vẫn đọc được — Go từng coi UNAUTH là từ chối
// (specs/048-attendance-sync/deltas/connect-unauth-auth-key-0.md). Comm key khác 0 đã bị chặn ở Dial.
func (c *Client) handshake(ctx context.Context, b budget) error {
	h, _, err := c.exchange(ctx, CmdConnect, nil, connectWait, b, libTimeoutWrite)
	if err != nil {
		return err
	}
	if h.Cmd != CmdAckUnauth {
		if err := ackErr(h, CmdConnect); err != nil {
			return err
		}
		c.session = h.Session
		return nil
	}
	c.session = h.Session
	h, _, err = c.exchange(ctx, CmdAuth, MakeCommKey(0, c.session), connectWait, b, libTimeoutWrite)
	if err != nil {
		return err
	}
	if h.Cmd != CmdAckOK {
		return &DeviceError{Cmd: CmdAuth, Reply: h.Cmd}
	}
	return nil
}

// maxWaitSecs là trần hạn chờ một lệnh (5 phút) — NestJS không kẹp (setTimeout của Node quá 2^31 ms chạy NGAY).
const maxWaitSecs = 300

// Close gửi CMD_EXIT (chờ tối đa 2 s — với kết nối đã chết chính lệnh đó sẽ treo) rồi đóng socket thô. Gọi nhiều lần an toàn.
// Chạy cả khi ctx đã huỷ (request bị ngắt giữa chừng): lời chào ra về là dọn dẹp, có trần 2 s riêng — bỏ nó thì máy giữ
// phiên tới khi tự hết hạn và từ chối lượt kết nối kế.
func (c *Client) Close(ctx context.Context) {
	if c == nil || c.tr == nil {
		return
	}
	if c.broken == nil {
		_, _, _ = c.exchange(context.WithoutCancel(ctx), CmdExit, nil, connectWait, newBudget(closeWait, whatClose), libTimeoutWrite)
	} else {
		// Kết nối hỏng: vẫn báo máy bỏ phiên (gửi, không chờ trả lời) — nhất là UDP, máy giữ phiên cũ thì lượt thử lại
		// ngay sau đó bị từ chối.
		c.nextReply()
		_ = c.tr.send(BuildRequest(CmdExit, c.session, c.reply, nil), time.Now().Add(min(c.wait, closeWait)))
	}
	_ = c.tr.close()
	c.tr = nil
}

// deadline chọn hạn chờ của một lệnh: hạn từng lệnh, rút về hạn thao tác và hạn của ctx nếu sớm hơn. byBudget cho biết
// hết giờ lúc đó là hạn thao tác (câu "<nhãn> quá Ns") hay hạn từng lệnh (mã thư viện).
func deadline(ctx context.Context, wait time.Duration, b budget) (time.Time, bool) {
	dl := time.Now().Add(wait)
	byBudget := false
	if !b.until.IsZero() && !b.until.After(dl) {
		dl, byBudget = b.until, true
	}
	if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
		dl, byBudget = cd, false
	}
	return dl, byBudget
}

// fail ghi nhận lỗi đường truyền: kết nối hỏng từ đây (trả lời trễ của lệnh này sẽ bị đọc nhầm cho lệnh sau), và đổi
// hết giờ thành TimeoutError đúng câu.
func (c *Client) fail(ctx context.Context, err error, byBudget bool, b budget, lib string) error {
	c.broken = err
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if Code(err) == CodeTimedOut {
		if byBudget && b.what != "" {
			return &TimeoutError{What: b.what, Secs: b.secs}
		}
		return &TimeoutError{Lib: lib}
	}
	return err
}

func (c *Client) nextReply() {
	c.reply = uint16((int(c.reply) + 1) % ushrtMax) //nolint:gosec // mod 65535 vừa u16
}

// exchange gửi một lệnh và chờ gói trả lời đầu tiên không phải sự kiện quẹt thẻ (CMD_REG_EVENT).
func (c *Client) exchange(ctx context.Context, cmd uint16, data []byte, wait time.Duration, b budget, lib string) (Header, []byte, error) {
	if c.broken != nil {
		return Header{}, nil, fmt.Errorf("%w: %w", ErrBroken, c.broken)
	}
	if err := ctx.Err(); err != nil {
		return Header{}, nil, err
	}
	if cmd == CmdConnect {
		c.session, c.reply = 0, 0
	} else {
		c.nextReply()
	}
	defer c.watch(ctx)()
	dl, byBudget := deadline(ctx, wait, b)
	if err := c.tr.send(BuildRequest(cmd, c.session, c.reply, data), dl); err != nil {
		return Header{}, nil, c.fail(ctx, err, byBudget, b, lib)
	}
	return c.recvUntil(ctx, dl, byBudget, b, lib)
}

// watch cắt I/O đang chờ khi ctx bị huỷ. Hàm trả về đợi abort chạy XONG nếu nó đã bắt đầu: abort chạy trễ sau khi lệnh
// đã trả sẽ đặt hạn quá khứ lên socket ngay lúc EnableDevice/Close (chạy với ctx không huỷ) đang gửi.
func (c *Client) watch(ctx context.Context) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		c.tr.abort()
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

func (c *Client) recvUntil(ctx context.Context, dl time.Time, byBudget bool, b budget, lib string) (Header, []byte, error) {
	for {
		pkt, _, err := c.tr.recv(dl)
		if err != nil {
			return Header{}, nil, c.fail(ctx, err, byBudget, b, lib)
		}
		h, payload, err := ParsePacket(pkt)
		if err != nil {
			return Header{}, nil, c.fail(ctx, err, byBudget, b, lib)
		}
		if h.Cmd == CmdRegEvent {
			continue
		}
		return h, payload, nil
	}
}

// ackErr: máy trả lời nhưng từ chối lệnh.
func ackErr(h Header, cmd uint16) error {
	switch h.Cmd {
	case CmdAckError, CmdAckUnauth, CmdAckUnknown:
		return &DeviceError{Cmd: cmd, Reply: h.Cmd}
	}
	return nil
}

// command gửi một lệnh thường (hạn từng lệnh = timeout của máy) và đòi máy không từ chối.
func (c *Client) command(ctx context.Context, cmd uint16, data []byte, b budget) ([]byte, error) {
	h, payload, err := c.exchange(ctx, cmd, data, c.wait, b, libTimeoutWrite)
	if err != nil {
		return nil, err
	}
	if err := ackErr(h, cmd); err != nil {
		return nil, err
	}
	return payload, nil
}

// Sizes là đếm của CMD_GET_FREE_SIZES.
type Sizes struct {
	Users       int
	Logs        int
	LogCapacity int
}

// Sizes đọc số người dùng / số lượt chấm (getInfo của thư viện: offset 24/40/72 tính cả header ⇒ 16/32/64 của thân).
func (c *Client) Sizes(ctx context.Context) (Sizes, error) {
	p, err := c.command(ctx, CmdGetFreeSizes, nil, budget{})
	if err != nil {
		return Sizes{}, err
	}
	if len(p) < 68 {
		return Sizes{}, &DeviceError{Cmd: CmdGetFreeSizes, Msg: fmt.Sprintf("trả lời GET_FREE_SIZES ngắn %d byte", len(p))}
	}
	return Sizes{
		Users:       int(binary.LittleEndian.Uint32(p[16:])),
		Logs:        int(binary.LittleEndian.Uint32(p[32:])),
		LogCapacity: int(binary.LittleEndian.Uint32(p[64:])),
	}, nil
}

// option đọc một tham số CMD_OPTIONS_RRQ ("~SerialNumber=…\0"): bỏ tiền tố `kw=` MỘT lần và mọi NUL, như thư viện.
func (c *Client) option(ctx context.Context, keyword string, utf bool) (string, error) {
	p, err := c.command(ctx, CmdOptionsRRQ, []byte(keyword), budget{})
	if err != nil {
		return "", err
	}
	var s string
	if utf {
		s = string(p)
		if !utf8.ValidString(s) {
			s = strings.ToValidUTF8(s, "\uFFFD")
		}
	} else {
		s = asciiString(p)
	}
	s = strings.Replace(s, keyword+"=", "", 1)
	return strings.ReplaceAll(s, "\x00", ""), nil
}

// SerialNumber đọc số sê-ri máy.
func (c *Client) SerialNumber(ctx context.Context) (string, error) {
	return c.option(ctx, "~SerialNumber", true)
}

// DeviceName đọc tên máy.
func (c *Client) DeviceName(ctx context.Context) (string, error) {
	return c.option(ctx, "~DeviceName", false)
}

// Platform đọc nền tảng máy.
func (c *Client) Platform(ctx context.Context) (string, error) {
	return c.option(ctx, "~Platform", false)
}

// Firmware đọc phiên bản firmware (lệnh 1100, chuỗi ASCII thô — còn NUL đuôi; DisplayString cắt).
func (c *Client) Firmware(ctx context.Context) (string, error) {
	p, err := c.command(ctx, CmdGetVersion, nil, budget{})
	if err != nil {
		return "", err
	}
	return asciiString(p), nil
}

// Time đọc mặt đồng hồ máy, giải mã vào loc (múi giờ quán).
func (c *Client) Time(ctx context.Context, loc *time.Location) (time.Time, error) {
	p, err := c.command(ctx, CmdGetTime, nil, budget{})
	if err != nil {
		return time.Time{}, err
	}
	if len(p) < 4 {
		return time.Time{}, &DeviceError{Cmd: CmdGetTime, Msg: "Invalid response received for time command"}
	}
	return DecodeTime(binary.LittleEndian.Uint32(p), loc), nil
}

// SetTime đặt mặt đồng hồ máy = các thành phần của wall theo wall.Location(). Nơi gọi truyền `now.In(locQuán)`.
func (c *Client) SetTime(ctx context.Context, wall time.Time) error {
	data := make([]byte, 32)
	binary.LittleEndian.PutUint32(data, EncodeTime(wall))
	_, err := c.command(ctx, CmdSetTime, data, newBudget(c.wait, whatSetTime))
	return err
}

// DisableDevice khoá bàn phím máy (không ai quẹt chen giữa lúc đọc).
func (c *Client) DisableDevice(ctx context.Context) error {
	_, err := c.command(ctx, CmdDisableDevice, reqDisableDevice, budget{})
	return err
}

// EnableDevice mở lại bàn phím máy. Kết nối đã hỏng (đọc log hết giờ…) thì VẪN gửi lệnh, không chờ trả lời: trả lời
// trễ không còn đọc được cho đúng, nhưng để máy khoá bàn phím sau một lượt đọc hỏng là tệ hơn (NestJS cũng gửi
// enableDevice trên socket cũ trong `finally`). Chạy cả khi ctx đã huỷ: request bị ngắt giữa lúc đọc log vẫn phải mở lại
// bàn phím (trần chờ là hạn từng lệnh, không phải ctx).
func (c *Client) EnableDevice(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	if c.broken != nil && c.tr != nil {
		c.nextReply()
		dl, _ := deadline(ctx, min(c.wait, closeWait), budget{})
		return c.tr.send(BuildRequest(CmdEnableDevice, c.session, c.reply, nil), dl)
	}
	_, err := c.command(ctx, CmdEnableDevice, nil, budget{})
	return err
}

// Attendances đọc TOÀN BỘ log chấm công (FREE_DATA → DATA_WRRQ → các lát → FREE_DATA), trong hạn ReadWait. Đọc
// thiếu một lát là LỖI — khác zkteco-js (trả phần đọc được khi lát sau hết giờ, im lặng): đối chiếu trên log thiếu sẽ
// xoá/NULL giờ máy của phiên mà phần mất có ghi.
func (c *Client) Attendances(ctx context.Context, loc *time.Location) ([]Log, error) {
	b := newBudget(c.readWait, whatRead)
	if _, err := c.command(ctx, CmdFreeData, nil, b); err != nil {
		return nil, err
	}
	data, err := c.readBuffer(ctx, reqAttendanceLogs, b)
	if err != nil {
		return nil, err
	}
	if _, err := c.command(ctx, CmdFreeData, nil, b); err != nil {
		return nil, err
	}
	size := RecordSizeTCP
	if c.transport == "UDP" {
		size = RecordSizeUDP
	}
	return decodeRecords(data, size, loc), nil
}

// readBuffer đòi một khối dữ liệu: máy trả thẳng CMD_DATA (khối nhỏ) hoặc ACK_OK/PREPARE_DATA kèm tổng cỡ ở
// thân[1:5], rồi tải tuần tự từng lát MaxChunk (một lát một lúc — đường chậm theo kịp, như thư viện).
func (c *Client) readBuffer(ctx context.Context, req []byte, b budget) ([]byte, error) {
	h, p, err := c.exchange(ctx, CmdDataWRRQ, req, c.wait, b, libTimeoutRequest)
	if err != nil {
		return nil, err
	}
	switch h.Cmd {
	case CmdData:
		return p, nil
	case CmdAckOK, CmdPrepareData:
	default:
		return nil, &DeviceError{Cmd: CmdDataWRRQ, Reply: h.Cmd}
	}
	if len(p) < 5 {
		return nil, &DeviceError{Cmd: CmdDataWRRQ, Msg: "trả lời DATA_WRRQ thiếu cỡ dữ liệu"}
	}
	size := int(binary.LittleEndian.Uint32(p[1:5]))
	if size > maxData {
		return nil, &DeviceError{Cmd: CmdDataWRRQ, Msg: fmt.Sprintf("máy khai %d byte log, vượt giới hạn %d", size, maxData)}
	}
	out := make([]byte, 0, size)
	for start := 0; start < size; start += MaxChunk {
		n := min(MaxChunk, size-start)
		chunk, err := c.readChunk(ctx, start, n, b)
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
	}
	return out, nil
}

// readChunk đòi lát [start, start+n): máy gửi PREPARE_DATA, một hay nhiều CMD_DATA, rồi ACK_OK. ACK_OK tới trước mọi gói
// của lát này là ACK đuôi trễ của lát trước — bỏ qua.
func (c *Client) readChunk(ctx context.Context, start, n int, b budget) ([]byte, error) {
	if c.broken != nil {
		return nil, fmt.Errorf("%w: %w", ErrBroken, c.broken)
	}
	req := make([]byte, 8)
	binary.LittleEndian.PutUint32(req[0:], uint32(start)) //nolint:gosec // start ≤ maxData
	binary.LittleEndian.PutUint32(req[4:], uint32(n))     //nolint:gosec // n ≤ MaxChunk
	c.nextReply()
	defer c.watch(ctx)()
	dl, byBudget := deadline(ctx, c.wait, b)
	if err := c.tr.send(BuildRequest(CmdDataRdy, c.session, c.reply, req), dl); err != nil {
		return nil, c.fail(ctx, err, byBudget, b, libTimeoutPacket)
	}
	buf := make([]byte, 0, n)
	seen := false
	for {
		dl, byBudget = deadline(ctx, c.wait, b)
		h, p, err := c.recvUntil(ctx, dl, byBudget, b, libTimeoutPacket)
		if err != nil {
			return nil, err
		}
		switch h.Cmd {
		case CmdPrepareData:
			seen = true
		case CmdData:
			seen = true
			buf = append(buf, p...)
			if len(buf) > n {
				return nil, c.desync(&DeviceError{Cmd: CmdDataRdy, Msg: fmt.Sprintf("máy gửi %d byte cho lát %d byte", len(buf), n)})
			}
			if len(buf) == n {
				return buf, c.awaitTrailingAck(ctx)
			}
		case CmdAckOK:
			if !seen {
				continue
			}
			return nil, c.desync(&DeviceError{Cmd: CmdDataRdy, Msg: fmt.Sprintf("máy báo xong lát khi mới gửi %d/%d byte", len(buf), n)})
		default:
			return nil, c.desync(&DeviceError{Cmd: CmdDataRdy, Reply: h.Cmd})
		}
	}
}

// desync: máy lệch giao thức giữa một lát — gói còn lại của lát sẽ bị đọc nhầm làm trả lời lệnh sau, nên kết nối hỏng
// từ đây (EnableDevice gửi không chờ, Close gửi EXIT không chờ).
func (c *Client) desync(err error) error {
	c.broken = err
	return err
}

// awaitTrailingAck chờ ACK_OK đuôi của lát vừa đủ. Hết hạn chờ ngắn mà chưa thấy thì vẫn coi lát là xong (chưa đọc dở
// byte nào nên luồng không lệch); lỗi đường truyền khác thì kết nối hỏng.
func (c *Client) awaitTrailingAck(ctx context.Context) error {
	dl := time.Now().Add(min(ackGrace, c.wait))
	if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
		dl = cd
	}
	for {
		pkt, desync, err := c.tr.recv(dl)
		if err != nil {
			if !desync && Code(err) == CodeTimedOut && ctx.Err() == nil {
				return nil
			}
			c.broken = err
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		h, _, err := ParsePacket(pkt)
		if err != nil {
			c.broken = err
			return err
		}
		if h.Cmd == CmdAckOK {
			return nil
		}
		if h.Cmd != CmdRegEvent {
			c.broken = &DeviceError{Cmd: CmdDataRdy, Reply: h.Cmd}
			return c.broken
		}
	}
}

// IsTimeout báo lỗi có phải hết giờ không (tiện cho nơi gọi).
func IsTimeout(err error) bool { return Code(err) == CodeTimedOut }

// IsCommKey báo lỗi có phải máy đặt comm key không.
func IsCommKey(err error) bool { return errors.Is(err, ErrCommKey) }
