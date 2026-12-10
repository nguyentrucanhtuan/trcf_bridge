package zk

import (
	"errors"
)

// WireError là lỗi của gói zk dạng JSON — để lỗi máy chấm công đi qua TRCF Bridge (048 delta bridge-chuyen-tiep) về tới
// server mà KHÔNG mất cấu trúc: Explain rẽ nhánh theo loại lỗi + mã errno của từng lượt thử (TCP từ chối + UDP im ≠ TCP
// im), nên chỉ gửi câu chữ thì server không dựng lại được đúng câu chẩn đoán.
//
// Gói này được CHÉP nguyên sang trcf_bridge/internal/zk (test so byte giữ hai bản không lệch) — đổi hình dạng ở đây là
// đổi giao thức giữa Bridge và server: chỉ THÊM trường, không đổi nghĩa trường cũ.
type WireError struct {
	// Kind: connect | timeout | device | comm_key | broken | other.
	Kind    string `json:"kind"`
	Message string `json:"message,omitempty"`
	// Code là mã errno kiểu Node (ECONNREFUSED…) — chỉ có ở Kind "other".
	Code string `json:"code,omitempty"`
	// What/Secs/Lib của TimeoutError.
	What string `json:"what,omitempty"`
	Secs int    `json:"secs,omitempty"`
	Lib  string `json:"lib,omitempty"`
	// Cmd/Reply/Msg của DeviceError.
	Cmd   uint16 `json:"cmd,omitempty"`
	Reply uint16 `json:"reply,omitempty"`
	// Attempts của ConnectError.
	Attempts []WireAttempt `json:"attempts,omitempty"`
}

// WireAttempt là một lượt thử bắt tay của ConnectError.
type WireAttempt struct {
	Transport string     `json:"transport"`
	Err       *WireError `json:"err,omitempty"`
}

// Các Kind của WireError.
const (
	WireConnect = "connect"
	WireTimeout = "timeout"
	WireDevice  = "device"
	WireCommKey = "comm_key"
	WireBroken  = "broken"
	WireOther   = "other"
)

// maxWireDepth chặn lồng vô hạn (ConnectError trong ConnectError) từ dữ liệu bên ngoài gửi lên.
const maxWireDepth = 3

// EncodeError đổi lỗi của gói zk thành WireError. nil ⇒ nil. Thứ tự kiểm khớp Code/Message: comm key → kết nối → kết
// nối hỏng → hết giờ → máy từ chối → còn lại (mang mã errno + câu Message).
func EncodeError(err error) *WireError {
	return encodeError(err, 0)
}

func encodeError(err error, depth int) *WireError {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrCommKey) {
		return &WireError{Kind: WireCommKey, Message: err.Error()}
	}
	var ce *ConnectError
	if depth < maxWireDepth && errors.As(err, &ce) {
		w := &WireError{Kind: WireConnect, Message: ce.Error()}
		for _, a := range ce.Attempts {
			w.Attempts = append(w.Attempts, WireAttempt{Transport: a.Transport, Err: encodeError(a.Err, depth+1)})
		}
		return w
	}
	// Kết nối hỏng xét TRƯỚC hết giờ: "hỏng vì lệnh trước hết giờ" vẫn phải giữ errors.Is(ErrBroken) ở server.
	if errors.Is(err, ErrBroken) {
		return &WireError{Kind: WireBroken, Message: Message(err), Code: Code(err)}
	}
	var te *TimeoutError
	if errors.As(err, &te) {
		return &WireError{Kind: WireTimeout, Message: te.Error(), What: te.What, Secs: te.Secs, Lib: te.Lib}
	}
	var de *DeviceError
	if errors.As(err, &de) {
		return &WireError{Kind: WireDevice, Message: de.Msg, Cmd: de.Cmd, Reply: de.Reply}
	}
	return &WireError{Kind: WireOther, Message: Message(err), Code: Code(err)}
}

// DecodeError dựng lại lỗi từ WireError, giữ đúng loại để Explain/Code/Message ra cùng kết quả như lỗi gốc. nil ⇒ nil.
// Kind lạ (Bridge mới hơn server) ⇒ lỗi "other" mang câu và mã gửi kèm.
func DecodeError(w *WireError) error {
	return decodeError(w, 0)
}

func decodeError(w *WireError, depth int) error {
	if w == nil {
		return nil
	}
	switch w.Kind {
	case WireCommKey:
		return ErrCommKey
	case WireConnect:
		if depth < maxWireDepth {
			ce := &ConnectError{}
			for _, a := range w.Attempts {
				e := decodeError(a.Err, depth+1)
				if e == nil {
					e = &codedError{msg: "lỗi không rõ"}
				}
				ce.Attempts = append(ce.Attempts, Attempt{Transport: a.Transport, Err: e})
			}
			if len(ce.Attempts) > 0 {
				return ce
			}
		}
	case WireTimeout:
		return &TimeoutError{What: w.What, Secs: w.Secs, Lib: w.Lib}
	case WireDevice:
		return &DeviceError{Cmd: w.Cmd, Reply: w.Reply, Msg: w.Message}
	case WireBroken:
		return &brokenError{cause: &codedError{code: w.Code, msg: w.Message}}
	}
	return &codedError{code: w.Code, msg: w.Message}
}

// codedError là lỗi dựng lại từ phía bên kia đường truyền: chỉ còn mã errno + câu. Code và Message nhận ra nó.
type codedError struct {
	code string
	msg  string
}

func (e *codedError) Error() string {
	if e.msg == "" {
		return "lỗi không rõ"
	}
	return e.msg
}

// brokenError giữ errors.Is(err, ErrBroken) cho lỗi "kết nối đã hỏng ở lệnh trước" đi qua đường truyền.
type brokenError struct{ cause *codedError }

func (e *brokenError) Error() string   { return e.cause.Error() }
func (e *brokenError) Unwrap() []error { return []error{ErrBroken, e.cause} }
