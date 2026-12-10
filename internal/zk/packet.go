// Package zk nói giao thức ZK của máy chấm công ZKTeco (TCP, dự phòng UDP) bằng thư viện chuẩn — port của `zkteco-js`
// 1.7.2 cộng các vá ở `trcf_erp_backend/src/attendance-devices/zk-client.service.ts` (spec 048, story 614.4a).
//
// Gói KHÔNG biết DB, quán, HTTP hay câu chữ người đọc: nó trả log thô đã giải mã vào múi giờ được truyền vào, và lỗi có
// cấu trúc (ConnectError, Explain → khoá i18n). Tách riêng để đường đồng bộ ở backend (internal/attendancesync), bước
// nghiệm thu máy thật (4b) và agent quầy (spec 048 §7) dùng chung một chỗ đọc máy.
package zk

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Mã lệnh (helper/command.js) — chỉ những lệnh gói này dùng.
const (
	CmdOptionsRRQ    uint16 = 11
	CmdGetFreeSizes  uint16 = 50
	CmdGetTime       uint16 = 201
	CmdSetTime       uint16 = 202
	CmdRegEvent      uint16 = 500
	CmdConnect       uint16 = 1000
	CmdExit          uint16 = 1001
	CmdEnableDevice  uint16 = 1002
	CmdDisableDevice uint16 = 1003
	CmdGetVersion    uint16 = 1100
	CmdAuth          uint16 = 1102
	CmdPrepareData   uint16 = 1500
	CmdData          uint16 = 1501
	CmdFreeData      uint16 = 1502
	CmdDataWRRQ      uint16 = 1503
	CmdDataRdy       uint16 = 1504
	CmdAckOK         uint16 = 2000
	CmdAckError      uint16 = 2001
	CmdAckUnauth     uint16 = 2005
	CmdAckUnknown    uint16 = 65535
)

// MaxChunk là cỡ một lát khi tải dữ liệu lớn (MAX_CHUNK của zkteco-js).
const MaxChunk = 65472

// ushrtMax là USHRT_MAX của thư viện: checksum và reply id đều mod 65535 (không phải 65536).
const ushrtMax = 65535

// HeaderSize là cỡ header ZK (cmd, checksum, session, reply — 4 × u16 LE).
const HeaderSize = 8

// tcpPrefixSize là cỡ khung TCP: magic 4 byte + độ dài u32 LE.
const tcpPrefixSize = 8

// tcpMagic mở đầu mọi khung TCP.
var tcpMagic = [4]byte{0x50, 0x50, 0x82, 0x7d}

// Dữ liệu yêu cầu cố định (REQUEST_DATA).
var (
	reqDisableDevice  = []byte{0, 0, 0, 0}
	reqAttendanceLogs = []byte{0x01, 0x0d, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
)

// AttendanceRequest là thân DATA_WRRQ đòi log chấm công — máy giả nhận diện bằng hai byte đầu.
func AttendanceRequest() []byte { return append([]byte(nil), reqAttendanceLogs...) }

// Header là 8 byte đầu của gói ZK.
type Header struct {
	Cmd      uint16
	Checksum uint16
	Session  uint16
	Reply    uint16
}

// Checksum là createChkSum của thư viện: cộng từng u16 LE (byte lẻ cuối cộng trần), mod 65535 SAU MỖI bước, rồi
// 65535 − tổng − 1.
func Checksum(b []byte) uint16 {
	sum := 0
	for i := 0; i < len(b); i += 2 {
		if i == len(b)-1 {
			sum += int(b[i])
		} else {
			sum += int(binary.LittleEndian.Uint16(b[i:]))
		}
		sum %= ushrtMax
	}
	return uint16(ushrtMax - sum - 1) //nolint:gosec // sum ∈ [0, 65534] ⇒ kết quả ∈ [0, 65534], vừa u16
}

// BuildRequest dựng gói lệnh ĐÚNG như createTCPHeader/createUDPHeader của zkteco-js (và create_header của pyzk): checksum
// tính trên gói mang `reply`, rồi trường reply được ghi đè bằng `reply+1` (mod 65535). Lệch khỏi cách này là máy thật có
// thể từ chối gói — máy giả kiểm đúng quy tắc đó (VerifyRequest).
func BuildRequest(cmd, session, reply uint16, data []byte) []byte {
	buf := make([]byte, HeaderSize+len(data))
	binary.LittleEndian.PutUint16(buf[0:], cmd)
	binary.LittleEndian.PutUint16(buf[4:], session)
	binary.LittleEndian.PutUint16(buf[6:], reply)
	copy(buf[HeaderSize:], data)
	binary.LittleEndian.PutUint16(buf[2:], Checksum(buf))
	binary.LittleEndian.PutUint16(buf[6:], uint16((int(reply)+1)%ushrtMax)) //nolint:gosec // mod 65535 vừa u16
	return buf
}

// BuildReply dựng gói trả lời của máy: checksum tính trên chính header cuối (máy không có quirk reply+1).
func BuildReply(cmd, session, reply uint16, data []byte) []byte {
	buf := make([]byte, HeaderSize+len(data))
	binary.LittleEndian.PutUint16(buf[0:], cmd)
	binary.LittleEndian.PutUint16(buf[4:], session)
	binary.LittleEndian.PutUint16(buf[6:], reply)
	copy(buf[HeaderSize:], data)
	binary.LittleEndian.PutUint16(buf[2:], Checksum(buf))
	return buf
}

// VerifyRequest kiểm checksum của gói lệnh theo quy tắc BuildRequest (tính lại với reply−1). Máy giả dùng để chứng minh
// client Go và zkteco-js dựng gói giống hệt nhau.
func VerifyRequest(pkt []byte) error {
	h, _, err := ParsePacket(pkt)
	if err != nil {
		return err
	}
	tmp := append([]byte(nil), pkt...)
	binary.LittleEndian.PutUint16(tmp[2:], 0)
	binary.LittleEndian.PutUint16(tmp[6:], uint16((int(h.Reply)+ushrtMax-1)%ushrtMax)) //nolint:gosec // mod 65535 vừa u16
	if want := Checksum(tmp); want != h.Checksum {
		return fmt.Errorf("checksum gói lệnh %d sai: có %d, đúng phải %d", h.Cmd, h.Checksum, want)
	}
	return nil
}

// ParsePacket tách header và thân của một gói ZK (đã bỏ khung TCP).
func ParsePacket(pkt []byte) (Header, []byte, error) {
	if len(pkt) < HeaderSize {
		return Header{}, nil, fmt.Errorf("gói ZK ngắn %d byte (cần ≥ %d)", len(pkt), HeaderSize)
	}
	return Header{
		Cmd:      binary.LittleEndian.Uint16(pkt[0:]),
		Checksum: binary.LittleEndian.Uint16(pkt[2:]),
		Session:  binary.LittleEndian.Uint16(pkt[4:]),
		Reply:    binary.LittleEndian.Uint16(pkt[6:]),
	}, pkt[HeaderSize:], nil
}

// FrameTCP bọc gói ZK vào khung TCP: magic + độ dài u32 LE.
func FrameTCP(pkt []byte) []byte {
	out := make([]byte, tcpPrefixSize+len(pkt))
	copy(out, tcpMagic[:])
	binary.LittleEndian.PutUint32(out[4:], uint32(len(pkt))) //nolint:gosec // gói ZK ≪ 4 GiB
	copy(out[tcpPrefixSize:], pkt)
	return out
}

// commKeyTicks là byte "ticks" pyzk dùng mặc định khi mã hoá khoá liên lạc.
const commKeyTicks = 50

// MakeCommKey mã hoá khoá liên lạc cho CMD_AUTH theo thuật toán ZK (`make_commkey` của pyzk): đảo bit khoá, cộng
// session, XOR "ZKSO", đổi chỗ hai nửa u16, XOR ticks. Máy trả CMD_ACK_UNAUTH cho CMD_CONNECT thì phải gửi khoá này
// (khoá 0 khi máy không đặt comm key) — xem specs/048-attendance-sync/deltas/connect-unauth-auth-key-0.md.
func MakeCommKey(key uint32, session uint16) []byte {
	var k uint32
	for i := range 32 {
		k <<= 1
		if key&(1<<i) != 0 {
			k |= 1
		}
	}
	k += uint32(session)
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], k)
	b[0] ^= 'Z'
	b[1] ^= 'K'
	b[2] ^= 'S'
	b[3] ^= 'O'
	b = [4]byte{b[2], b[3], b[0], b[1]}
	const t = commKeyTicks
	return []byte{b[0] ^ t, b[1] ^ t, t, b[3] ^ t}
}

// errBadMagic: khung TCP không mở đầu bằng 50 50 82 7d — cổng đó là dịch vụ khác, không phải máy chấm công.
var errBadMagic = errors.New("khung TCP không có magic 50 50 82 7d (cổng không phải dịch vụ ZK)")

// parseTCPPrefix đọc độ dài gói từ khung TCP 8 byte.
func parseTCPPrefix(p []byte) (int, error) {
	if len(p) < tcpPrefixSize || [4]byte(p[:4]) != tcpMagic {
		return 0, errBadMagic
	}
	return int(binary.LittleEndian.Uint32(p[4:])), nil
}

// ParseTCPPrefix là parseTCPPrefix cho máy giả.
func ParseTCPPrefix(p []byte) (int, error) { return parseTCPPrefix(p) }

// TCPPrefixSize là cỡ khung TCP (cho máy giả).
const TCPPrefixSize = tcpPrefixSize

// cmdName đổi mã lệnh trả về thành tên như exportErrorMessage (để câu lỗi đọc được).
func cmdName(cmd uint16) string {
	switch cmd {
	case CmdAckOK:
		return "CMD_ACK_OK"
	case CmdAckError:
		return "CMD_ACK_ERROR"
	case CmdAckUnauth:
		return "CMD_ACK_UNAUTH"
	case CmdAckUnknown:
		return "CMD_ACK_UNKNOWN"
	case CmdData:
		return "CMD_DATA"
	case CmdPrepareData:
		return "CMD_PREPARE_DATA"
	default:
		return fmt.Sprintf("cmd %d", cmd)
	}
}
