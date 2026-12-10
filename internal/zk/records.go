package zk

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Cỡ bản ghi log chấm công: TCP 40 byte (decodeRecordData40), UDP 16 byte (decodeRecordData16).
const (
	RecordSizeTCP = 40
	RecordSizeUDP = 16
)

// Log là một lần quẹt đọc từ máy: mã nhân viên trên máy (đã cắt khoảng trắng, khác rỗng) và mốc thời gian — mặt đồng hồ
// máy đã giải mã vào múi giờ quán, tức một THỜI ĐIỂM THẬT.
type Log struct {
	UserID string
	Time   time.Time
}

// asciiString là `buf.toString('ascii')` của Node: bỏ bit cao từng byte rồi đọc như latin1.
func asciiString(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c & 0x7f))
	}
	return sb.String()
}

// cString là `.toString('ascii').split('\0').shift()` — phần trước NUL đầu tiên.
func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return asciiString(b)
}

// decodeRecords giải mã khối log thô: bỏ 4 byte đầu (tổng cỡ), rồi từng bản ghi size byte. Bản ghi không mã nhân viên
// bị bỏ (normalizeLogs) thay vì làm chết cả lần đọc.
//
// Bản UDP bỏ hẳn nhánh `data.mode ? 8 : 16` của zkteco-js: thư viện đặt mode 8 khi máy trả CMD_DATA thẳng, rồi cắt bản
// ghi 8 byte trên dữ liệu 16 byte — log đọc ra sai hết (lỗi thư viện, không phải định dạng máy).
func decodeRecords(data []byte, size int, loc *time.Location) []Log {
	if len(data) < 4 {
		return []Log{}
	}
	data = data[4:]
	out := make([]Log, 0, len(data)/size)
	for len(data) >= size {
		rec := data[:size]
		data = data[size:]
		var user string
		var raw uint32
		if size == RecordSizeTCP {
			user = cString(rec[2:11])
			raw = binary.LittleEndian.Uint32(rec[27:])
		} else {
			user = strconv.Itoa(int(binary.LittleEndian.Uint16(rec[0:])))
			raw = binary.LittleEndian.Uint32(rec[4:])
		}
		user = jsTrim(user)
		if user == "" {
			continue
		}
		out = append(out, Log{UserID: user, Time: DecodeTime(raw, loc)})
	}
	return out
}

// EncodeRecordTCP dựng một bản ghi 40 byte (máy giả, test). userID tối đa 9 byte ASCII.
func EncodeRecordTCP(sn uint16, userID string, t time.Time) []byte {
	rec := make([]byte, RecordSizeTCP)
	binary.LittleEndian.PutUint16(rec[0:], sn)
	copy(rec[2:11], userID)
	rec[26] = 1 // type
	binary.LittleEndian.PutUint32(rec[27:], EncodeTime(t))
	return rec
}

// EncodeRecordUDP dựng một bản ghi 16 byte (máy giả, test). userID phải là số 0..65535.
func EncodeRecordUDP(userID uint16, t time.Time) []byte {
	rec := make([]byte, RecordSizeUDP)
	binary.LittleEndian.PutUint16(rec[0:], userID)
	binary.LittleEndian.PutUint32(rec[4:], EncodeTime(t))
	return rec
}

// DisplayString là `ZkClientService.str` của NestJS: máy trả chuỗi C có đệm (firmware `"Ver 6.60 Feb  7 2025\0"`, tên
// máy `" "` — đo trên ZMM510_TFT 06/08). Bỏ ký tự điều khiển U+0000–U+001F, U+007F, cắt khoảng trắng hai đầu; trắng ⇒ nil.
func DisplayString(s string) *string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	clean := strings.Map(func(r rune) rune {
		if r <= 0x1f || r == 0x7f {
			return -1
		}
		return r
	}, s)
	clean = jsTrim(clean)
	if clean == "" {
		return nil
	}
	return &clean
}

// jsTrim là String.prototype.trim của JS: khác strings.TrimSpace ở U+FEFF (JS cắt, Go không) và U+0085 (Go cắt, JS không).
func jsTrim(s string) string {
	return strings.TrimFunc(s, IsJSSpace)
}

// IsJSSpace là tập WhiteSpace + LineTerminator của ECMAScript (cái `trim()` cắt).
func IsJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
