package attendance

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk/zkfake"
)

// Múi giờ treo tường ở quán (máy giả chạy theo nó) — cầu nối không biết, chỉ trả mặt đồng hồ.
var tokyo = func() *time.Location {
	l, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		panic(err)
	}
	return l
}()

func fake(t *testing.T, cfg zkfake.Config) *zkfake.Device {
	t.Helper()
	if cfg.Loc == nil {
		cfg.Loc = tokyo
	}
	if cfg.Gap == 0 {
		cfg.Gap = time.Millisecond
	}
	d, err := zkfake.Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Close()
		if errs := d.Errors(); len(errs) > 0 {
			t.Errorf("máy giả ghi nhận gói sai giao thức: %v", errs)
		}
	})
	return d
}

func task(d *zkfake.Device, op string) Task {
	return Task{Op: op, Host: d.Host(), Port: d.Port(), Timeout: 1, BudgetMS: 5000}
}

func wall(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.ParseInLocation(zk.WallLayout, s, tokyo)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func TestTestTraThongTinMayVaGioMatDongHo(t *testing.T) {
	d := fake(t, zkfake.Config{Serial: "CKJ1\x00\x00", Firmware: "Ver 6.60", Platform: "ZMM510", Users: 3, Skew: 2 * time.Minute,
		Logs: []zkfake.Log{{UserID: "7", Time: wall(t, "2026-11-10 08:00:00")}}})
	res := Execute(context.Background(), task(d, OpTest), time.Now())
	if !res.OK || res.Error != nil {
		t.Fatalf("muốn OK, được %+v", res)
	}
	if *res.UserCount != 3 || *res.LogCount != 1 {
		t.Fatalf("đếm sai: %d người, %d log", *res.UserCount, *res.LogCount)
	}
	// Chuỗi gửi đi THÔ như client zk trả (có thể còn NUL) — ERP làm sạch bằng zk.DisplayString như đường gọi thẳng.
	if *zk.DisplayString(*res.Serial) != "CKJ1" || *zk.DisplayString(*res.Firmware) != "Ver 6.60" || *zk.DisplayString(*res.Platform) != "ZMM510" {
		t.Fatalf("thông tin máy sai: %q %q %q", *res.Serial, *res.Firmware, *res.Platform)
	}
	// Giờ máy là mặt đồng hồ máy (Tokyo + lệch 2 phút) — giải mã theo Tokyo phải ra ≈ now+2'.
	got, err := time.ParseInLocation(zk.WallLayout, *res.DeviceTime, tokyo)
	if err != nil {
		t.Fatal(err)
	}
	if diff := got.Sub(time.Now().Add(2 * time.Minute)); diff < -3*time.Second || diff > 3*time.Second {
		t.Fatalf("giờ máy %s lệch %v so với mặt đồng hồ máy", *res.DeviceTime, diff)
	}
	time.Sleep(20 * time.Millisecond)
	res.StampAge(time.Now())
	if res.ClockAgeMS < 20 {
		t.Fatalf("clock_age_ms phải tính tới lúc gửi, được %d", res.ClockAgeMS)
	}
	if d.Disabled() != 0 {
		t.Fatal("thử kết nối không khoá bàn phím")
	}
}

func TestReadTraLogMatDongHoVaMoLaiBanPhim(t *testing.T) {
	logs := []zkfake.Log{{UserID: "7", Time: wall(t, "2026-11-10 08:00:00")}, {UserID: "8", Time: wall(t, "2026-11-10 23:30:00")}}
	for i := range 1700 { // > một lát 65472 byte ⇒ đọc nhiều lát
		logs = append(logs, zkfake.Log{UserID: "500", Time: wall(t, "2026-10-01 06:00:00").Add(time.Duration(i) * time.Minute)})
	}
	d := fake(t, zkfake.Config{Logs: logs})
	res := Execute(context.Background(), task(d, OpRead), time.Now())
	if !res.OK {
		t.Fatalf("muốn OK, được %+v", res.Error)
	}
	if len(res.Logs) != len(logs) {
		t.Fatalf("muốn %d log, được %d", len(logs), len(res.Logs))
	}
	if res.Logs[0] != [2]string{"7", "2026-11-10 08:00:00"} || res.Logs[1] != [2]string{"8", "2026-11-10 23:30:00"} {
		t.Fatalf("log phải là mặt đồng hồ máy, không đổi múi giờ: %v", res.Logs[:2])
	}
	if res.DeviceTime == nil || res.ClockRead.IsZero() {
		t.Fatal("đọc log cũng đọc giờ máy để ERP đối chiếu đồng hồ")
	}
	if d.Disabled() != 0 {
		t.Fatal("đọc xong phải mở lại bàn phím")
	}
}

func TestSetTimeDatWallCongThoiGianTuLucNhan(t *testing.T) {
	d := fake(t, zkfake.Config{})
	received := time.Now().Add(-3 * time.Second) // việc đã nằm 3 s (chờ chỗ) trước khi chạy
	tk := task(d, OpSetTime)
	tk.Wall = "2026-11-10 10:02:03"
	res := Execute(context.Background(), tk, received)
	if !res.OK {
		t.Fatalf("muốn OK, được %+v", res.Error)
	}
	if res.TimeSet != "2026-11-10 10:02:06" {
		t.Fatalf("muốn đặt wall + 3 s = 10:02:06, được %s", res.TimeSet)
	}
	if got := d.SetTimes(); len(got) != 1 || got[0] != zk.EncodeTime(wall(t, "2026-11-10 10:02:06")) {
		t.Fatalf("máy nhận %v", got)
	}

	tk.Wall = "không phải giờ"
	if res := Execute(context.Background(), tk, time.Now()); res.OK || res.Error == nil {
		t.Fatal("giờ hỏng phải báo lỗi")
	}
}

// Lỗi máy đi qua dây (JSON) rồi giải mã ở ERP phải ra ĐÚNG câu chẩn đoán như ERP tự gọi máy.
func TestLoiMayGiuNguyenChanDoanQuaDay(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  zkfake.Config
	}{
		{"cổng đóng", zkfake.Config{TCP: zkfake.TCPRefuse, UDP: zkfake.UDPSilent}},
		{"im", zkfake.Config{TCP: zkfake.TCPSilent}},
		{"ngắt ngang", zkfake.Config{TCP: zkfake.TCPReset}},
	} {
		d := fake(t, c.cfg)
		tk := task(d, OpTest)
		res := Execute(context.Background(), tk, time.Now())
		if res.OK || res.Error == nil {
			t.Fatalf("%s: muốn lỗi, được OK", c.name)
		}
		raw, _ := json.Marshal(res)
		var back Result
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		// Mã errno (thứ zk.Explain chọn câu theo) trùng đường ERP tự gọi máy. Câu thô có thể khác "read"/"write"
		// tuỳ lúc máy ngắt, nên so câu trên CÙNG một lỗi đi vòng qua dây.
		_, direct := zk.Dial(context.Background(), zk.Target{Host: tk.Host, Port: tk.Port, Timeout: tk.Timeout})
		if zk.Code(zk.DecodeError(back.Error)) != zk.Code(direct) {
			t.Fatalf("%s: mã qua dây %q ≠ gọi thẳng %q", c.name, zk.Code(zk.DecodeError(back.Error)), zk.Code(direct))
		}
		round := zk.DecodeError(zk.EncodeError(direct))
		if zk.Code(round) != zk.Code(direct) || zk.Message(round) != zk.Message(direct) || round.Error() != direct.Error() {
			t.Fatalf("%s: đi vòng qua dây mất chẩn đoán: %q/%q ≠ %q/%q", c.name, zk.Code(round), zk.Message(round), zk.Code(direct), zk.Message(direct))
		}
	}
}

func TestHetBudgetThiBaoHetGio(t *testing.T) {
	d := fake(t, zkfake.Config{ReadDelay: 3 * time.Second, Logs: []zkfake.Log{{UserID: "7", Time: wall(t, "2026-11-10 08:00:00")}}})
	tk := task(d, OpRead)
	tk.BudgetMS = 1200
	start := time.Now()
	res := Execute(context.Background(), tk, start)
	if el := time.Since(start); el > 2500*time.Millisecond {
		t.Fatalf("phải dừng theo budget 1,2 s, mất %v", el)
	}
	if res.OK {
		t.Fatal("hết budget mà vẫn OK")
	}
	if !zk.IsTimeout(zk.DecodeError(res.Error)) && res.Error.Kind != "timeout" && res.Error.Kind != "broken" {
		t.Fatalf("muốn lỗi hết giờ, được %+v", res.Error)
	}
}

func TestThaoTacLaVaDiaChiHong(t *testing.T) {
	for _, tk := range []Task{{Op: "format_disk", Host: "127.0.0.1", Port: 4370}, {Op: OpTest, Host: "", Port: 4370}, {Op: OpTest, Host: "127.0.0.1", Port: 0}} {
		res := Execute(context.Background(), tk, time.Now())
		if res.OK || res.Error == nil || zk.DecodeError(res.Error) == nil {
			t.Fatalf("%+v: muốn lỗi có câu, được %+v", tk, res)
		}
		if errors.Is(zk.DecodeError(res.Error), zk.ErrCommKey) {
			t.Fatal("không được giả làm lỗi khoá liên lạc")
		}
	}
}
