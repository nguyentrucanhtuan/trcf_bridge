package zk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
)

// Mã lỗi (đặt tên theo errno của Node, vì câu chẩn đoán NestJS rẽ nhánh theo đúng mấy mã này).
const (
	CodeRefused     = "ECONNREFUSED"
	CodeHostUnreach = "EHOSTUNREACH"
	CodeNetUnreach  = "ENETUNREACH"
	CodeHostDown    = "EHOSTDOWN"
	CodeTimedOut    = "ETIMEDOUT"
	CodeReset       = "ECONNRESET"
	CodeAddrInUse   = "EADDRINUSE"
)

// ErrCommKey: máy đặt khoá liên lạc (comm key) — gói chưa hiện thực CMD_AUTH (giới hạn kế thừa NestJS, xem
// specs/048-attendance-sync/IMPROVEMENTS.md). Trả TRƯỚC khi mở kết nối nào.
var ErrCommKey = errors.New("zk: comm key chưa hỗ trợ")

// ErrBroken: kết nối đã hỏng ở một lệnh trước (đọc dở khung, hết giờ) — các lệnh sau không gửi nữa, vì trả lời trễ
// của lệnh cũ sẽ bị đọc nhầm thành trả lời của lệnh mới.
var ErrBroken = errors.New("zk: kết nối đã hỏng ở lệnh trước")

// TimeoutError là lỗi hết giờ. What khác rỗng: hạn chờ do NestJS tự đặt (withDeadline) — câu y
// `${what} quá ${N}s (timed out)`. What rỗng: hạn chờ từng gói của thư viện — câu là mã của thư viện
// (TIMEOUT_ON_WRITING_MESSAGE…). Hai câu chỉ lộ ra ở `setTimeFailed{error}` và câu chẩn đoán dự phòng.
type TimeoutError struct {
	What string
	Secs int
	Lib  string
}

func (e *TimeoutError) Error() string {
	if e.What != "" {
		return fmt.Sprintf("%s quá %ds (timed out)", e.What, e.Secs)
	}
	return e.Lib
}

// Timeout cho net.Error-style kiểm.
func (e *TimeoutError) Timeout() bool { return true }

// DeviceError: máy trả lời nhưng từ chối lệnh (CMD_ACK_ERROR, CMD_ACK_UNAUTH…) hoặc trả gói sai dạng.
type DeviceError struct {
	Cmd   uint16
	Reply uint16
	Msg   string
}

func (e *DeviceError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return fmt.Sprintf("máy trả %s cho lệnh %d", cmdName(e.Reply), e.Cmd)
}

// Attempt là một lần thử bắt tay trên một loại kết nối.
type Attempt struct {
	Transport string // "TCP" | "UDP"
	Err       error
}

// Code là mã lỗi của lần thử (rỗng nếu không bóc được).
func (a Attempt) Code() string { return Code(a.Err) }

// ConnectError: thử hết TCP (và UDP khi TCP bị từ chối) đều không vào được — mang kết quả TỪNG lần thử, vì chẩn đoán
// đúng phụ thuộc tổ hợp (TCP từ chối + UDP im = máy sống nhưng tắt dịch vụ; TCP im = không có máy).
type ConnectError struct {
	Attempts []Attempt
}

// Error y ZkConnectError: "TCP: … | UDP: …".
func (e *ConnectError) Error() string {
	parts := make([]string, len(e.Attempts))
	for i, a := range e.Attempts {
		parts[i] = a.Transport + ": " + Message(a.Err)
	}
	return strings.Join(parts, " | ")
}

// Unwrap cho errors.Is/As đi xuống từng lần thử.
func (e *ConnectError) Unwrap() []error {
	out := make([]error, len(e.Attempts))
	for i, a := range e.Attempts {
		out[i] = a.Err
	}
	return out
}

func (e *ConnectError) code(transport string) string {
	for _, a := range e.Attempts {
		if a.Transport == transport {
			return a.Code()
		}
	}
	return ""
}

func (e *ConnectError) tried(transport string) bool {
	for _, a := range e.Attempts {
		if a.Transport == transport {
			return true
		}
	}
	return false
}

// Code bóc mã lỗi từ CẤU TRÚC lỗi (errno, net.Error.Timeout), không dò chữ. Rỗng khi không nhận ra.
func Code(err error) string {
	if err == nil {
		return ""
	}
	var te *TimeoutError
	switch {
	case errors.As(err, &te):
		return CodeTimedOut
	case errors.Is(err, syscall.ECONNREFUSED):
		return CodeRefused
	case errors.Is(err, syscall.EHOSTUNREACH):
		return CodeHostUnreach
	case errors.Is(err, syscall.ENETUNREACH):
		return CodeNetUnreach
	case errors.Is(err, syscall.EHOSTDOWN):
		return CodeHostDown
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		// Máy đóng kết nối giữa chừng (EOF) cùng hậu quả với RST: "máy ngắt ngang khi đang trao đổi".
		return CodeReset
	case errors.Is(err, syscall.EADDRINUSE):
		return CodeAddrInUse
	case errors.Is(err, syscall.ETIMEDOUT), errors.Is(err, os.ErrDeadlineExceeded),
		errors.Is(err, context.DeadlineExceeded):
		return CodeTimedOut
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return CodeTimedOut
	}
	// Lỗi dựng lại từ dữ liệu Bridge gửi về (wire.go): mã đã bóc sẵn ở phía Bridge. Xét SAU các loại có cấu trúc để
	// ConnectError nhiều lượt thử ra cùng mã như lỗi gốc.
	var cd *codedError
	if errors.As(err, &cd) {
		return cd.code
	}
	return ""
}

// Message là câu lỗi ngắn của một lần thử — dạng Node (`connect ECONNREFUSED 10.0.0.5:4370`) khi bóc được errno, để
// câu `setTimeFailed{error}` / câu dự phòng giống bản NestJS; còn lại là câu lỗi Go.
func Message(err error) string {
	if err == nil {
		return ""
	}
	var te *TimeoutError
	if errors.As(err, &te) {
		return te.Error()
	}
	var de *DeviceError
	if errors.As(err, &de) {
		return de.Error()
	}
	var cd *codedError
	if errors.As(err, &cd) {
		return cd.Error()
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		if code := Code(err); code != "" && code != CodeTimedOut {
			addr := ""
			if oe.Addr != nil {
				addr = " " + oe.Addr.String()
			}
			op := oe.Op
			if op == "dial" {
				op = "connect"
			}
			return op + " " + code + addr
		}
	}
	return err.Error()
}
