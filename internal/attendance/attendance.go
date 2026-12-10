// Package attendance — việc CHẤM CÔNG của cầu nối (048 delta bridge-chuyen-tiep).
//
// ERP chạy trên VPS không với tới máy chấm công ZKTeco nằm trong mạng quán. Máy quầy
// chạy cầu nối thì với tới được, nên ERP nhờ nó làm đúng BA thao tác với máy:
//
//   - test     — bắt tay, đếm người/log, đọc giờ máy, serial/tên/firmware/nền tảng
//   - read     — đọc giờ máy rồi đọc TOÀN BỘ log thô (khoá bàn phím trong lúc đọc)
//   - set_time — ghi giờ vào máy
//
// "Cầu nối phải ngu": ở đây KHÔNG có múi giờ quán, ghép vào/ra, chống trùng, câu chẩn
// đoán. Giờ máy và log trả dạng MẶT ĐỒNG HỒ ("2006-01-02 15:04:05") — ERP tự giải mã
// theo múi giờ quán. Lỗi trả dạng `zk.WireError` để ERP dựng lại ĐÚNG câu chẩn đoán như
// khi nó tự gọi máy. Đồng hồ của máy quầy cũng không cần đúng: ERP tính lệch giờ với
// `clock_age_ms` (bao lâu từ lúc đọc giờ máy tới lúc gửi) chứ không với giờ máy quầy.
package attendance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk"
)

// Thao tác ERP giao (khớp `bridgejob.Op*` bên backend).
const (
	OpTest    = "test"
	OpRead    = "read"
	OpSetTime = "set_time"
)

// Task — việc ERP giao, khoá `attendance` của việc trên `/bridge/jobs/next`.
//
// Không có mật khẩu máy: client ZK chỉ làm được với khoá liên lạc 0, máy đặt khoá
// khác bị ERP chặn TRƯỚC khi giao việc.
type Task struct {
	Op      string `json:"op"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Timeout int    `json:"timeout"`
	// BudgetMS — phải xong (kể cả thất bại) trong bấy nhiêu mili-giây tính từ lúc nhận
	// việc. ERP chờ thêm một khoảng cho đường truyền rồi bỏ kết quả muộn.
	BudgetMS int64 `json:"budget_ms"`
	// Wall — chỉ set_time: mặt đồng hồ QUÁN lúc ERP giao việc. Đặt vào máy
	// `Wall + thời gian từ lúc nhận việc`, nên không dùng tới đồng hồ máy quầy.
	Wall string `json:"wall,omitempty"`
}

// Result — kết quả THÔ gửi về `/bridge/attendance-jobs/{id}/result` (khớp
// `bridgejob.Result` bên backend; ERP từ chối trường lạ).
type Result struct {
	OK    bool          `json:"ok"`
	Error *zk.WireError `json:"error,omitempty"`

	DeviceTime *string `json:"device_time,omitempty"`
	ClockAgeMS int64   `json:"clock_age_ms,omitempty"`

	UserCount  *int    `json:"user_count,omitempty"`
	LogCount   *int    `json:"log_count,omitempty"`
	Serial     *string `json:"serial,omitempty"`
	DeviceName *string `json:"device_name,omitempty"`
	Firmware   *string `json:"firmware,omitempty"`
	Platform   *string `json:"platform,omitempty"`

	// Logs — mỗi log là [mã nhân viên trên máy, mặt đồng hồ].
	Logs [][2]string `json:"logs,omitempty"`

	TimeSet string `json:"time_set,omitempty"`

	// ClockRead — lúc đọc được giờ máy (đồng hồ ĐƠN ĐIỆU của máy quầy). Không gửi đi:
	// người gửi tính ClockAgeMS từ đây ngay trước MỖI lượt gửi, để lượt gửi lại vẫn
	// cho ERP đúng độ tuổi của giờ máy.
	ClockRead time.Time `json:"-"`
}

// StampAge điền ClockAgeMS theo thời điểm gửi.
func (r *Result) StampAge(now time.Time) {
	if r.ClockRead.IsZero() {
		r.ClockAgeMS = 0
		return
	}
	r.ClockAgeMS = max(now.Sub(r.ClockRead).Milliseconds(), 0)
}

// defaultBudget — ERP luôn gửi budget_ms; thiếu thì vẫn phải có hạn (một phiên đọc treo
// giữ máy chấm công khoá bàn phím, nhân viên không chấm được).
const defaultBudget = 90 * time.Second

func failed(err error) Result { return Result{Error: zk.EncodeError(err)} }

// Execute làm một việc với máy chấm công trong hạn `received + BudgetMS`. Không bao giờ
// trả lỗi Go: mọi thất bại nằm trong Result (OK=false) để ERP dựng câu chẩn đoán.
func Execute(ctx context.Context, task Task, received time.Time) Result {
	budget := time.Duration(task.BudgetMS) * time.Millisecond
	if budget <= 0 {
		budget = defaultBudget
	}
	ctx, cancel := context.WithDeadline(ctx, received.Add(budget))
	defer cancel()

	var wall time.Time
	switch task.Op {
	case OpTest, OpRead:
	case OpSetTime:
		w, err := time.ParseInLocation(zk.WallLayout, task.Wall, time.UTC)
		if err != nil {
			return failed(fmt.Errorf("ERP gửi giờ cần đặt không đọc được (%q)", task.Wall))
		}
		wall = w
	default:
		// Bridge bản này chưa biết thao tác đó (ERP mới hơn) — báo rõ thay vì im.
		return failed(fmt.Errorf("cầu nối chưa biết thao tác chấm công %q — cập nhật cầu nối", task.Op))
	}
	if task.Host == "" || task.Port <= 0 || task.Port > 65535 {
		return failed(errors.New("ERP gửi địa chỉ máy chấm công không hợp lệ"))
	}

	c, err := zk.Dial(ctx, zk.Target{Host: task.Host, Port: task.Port, Timeout: task.Timeout})
	if err != nil {
		return failed(err)
	}
	defer c.Close(ctx)

	res := Result{OK: true}
	switch task.Op {
	case OpTest:
		// Cùng thứ tự với đường ERP tự gọi máy: đếm → giờ máy → thông tin. Mỗi thứ MỀM:
		// thiếu serial không làm hỏng cả lần kiểm tra.
		if s, err := c.Sizes(ctx); err == nil {
			res.UserCount, res.LogCount = &s.Users, &s.Logs
		}
		res.readClock(ctx, c)
		res.Serial = soft(c.SerialNumber(ctx))
		res.DeviceName = soft(c.DeviceName(ctx))
		res.Firmware = soft(c.Firmware(ctx))
		res.Platform = soft(c.Platform(ctx))
	case OpRead:
		res.readClock(ctx, c)
		_ = c.DisableDevice(ctx)
		logs, err := c.Attendances(ctx, time.UTC)
		// Mở lại bàn phím LUÔN chạy, kể cả khi đọc lỗi: khoá mãi thì nhân viên không chấm
		// được công.
		if enErr := c.EnableDevice(ctx); enErr != nil {
			Logf("⚠ mở lại bàn phím máy chấm công %s lỗi: %v — kiểm tra máy", c.Transport(), enErr)
		}
		if err != nil {
			return failed(err)
		}
		res.Logs = make([][2]string, len(logs))
		for i, l := range logs {
			res.Logs[i] = [2]string{l.UserID, l.Time.Format(zk.WallLayout)}
		}
	case OpSetTime:
		at := wall.Add(time.Since(received))
		if err := c.SetTime(ctx, at); err != nil {
			return failed(err)
		}
		res.TimeSet = at.Format(zk.WallLayout)
	}
	return res
}

// readClock đọc giờ máy (MỀM) dạng mặt đồng hồ — giải mã theo UTC chỉ để giữ nguyên các
// trường ngày giờ, không mang nghĩa múi giờ.
func (r *Result) readClock(ctx context.Context, c *zk.Client) {
	if dt, err := c.Time(ctx, time.UTC); err == nil {
		s := dt.Format(zk.WallLayout)
		r.DeviceTime = &s
	}
	r.ClockRead = time.Now()
}

func soft(s string, err error) *string {
	if err != nil {
		return nil
	}
	return &s
}

// Logf — nơi gói ghi nhật ký; core gắn vào nhật ký chung.
var Logf = func(format string, a ...any) {}
