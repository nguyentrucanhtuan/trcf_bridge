package transport

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nguyentrucanhtuan/trcf_bridge/internal/attendance"
)

// Việc chấm công đi chung long-poll: `kind` + `attendance` giải mã được; việc in (không có
// `kind`) vẫn như cũ.
func TestNextJobGiaiMaViecChamCong(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(CapsHeader) != Caps {
			t.Errorf("lượt hỏi việc phải khai khả năng chấm công, header = %q", r.Header.Get(CapsHeader))
		}
		_, _ = w.Write([]byte(`{"job_id":9,"kind":"attendance","attendance":{"op":"set_time","host":"192.168.1.68","port":8818,"timeout":5,"budget_ms":15000,"wall":"2026-12-10 11:00:00"}}`))
	}))
	defer srv.Close()
	job, err := New(srv.URL, "tok", "test").NextJob(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := attendance.Task{Op: "set_time", Host: "192.168.1.68", Port: 8818, Timeout: 5, BudgetMS: 15000, Wall: "2026-12-10 11:00:00"}
	if job.ID != 9 || job.Kind != KindAttendance || job.Attendance == nil || *job.Attendance != want {
		t.Fatalf("giải mã sai: %+v %+v", job, job.Attendance)
	}
}

// Nhịp sống cũng khai khả năng (ERP lưu để form máy chấm công cảnh báo Bridge bản cũ).
func TestHeartbeatKhaiKhaNangChamCong(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get(CapsHeader))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	if _, err := New(srv.URL, "tok", "test").Heartbeat(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.Load() != Caps {
		t.Fatalf("heartbeat header = %v", got.Load())
	}
}

// Kết quả chấm công: nén gzip, clock_age_ms tính lại MỖI lượt gửi, thử lại khi 5xx, không
// thử lại khi 4xx (việc không thuộc máy quầy này).
func TestReportAttendanceNenVaThuLai(t *testing.T) {
	var calls atomic.Int32
	ages := make(chan int64, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.URL.Path != "/bridge/attendance-jobs/5/result" || r.Header.Get("Content-Encoding") != "gzip" {
			t.Errorf("sai đường/thiếu gzip: %s %q", r.URL.Path, r.Header.Get("Content-Encoding"))
		}
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.NewDecoder(zr).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, leaked := body["ClockRead"]; leaked {
			t.Error("ClockRead (đồng hồ máy quầy) không được gửi lên")
		}
		ages <- int64(body["clock_age_ms"].(float64))
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", "test")
	c.reportWait = 50 * time.Millisecond
	dt := "2026-12-10 11:00:00"
	res := attendance.Result{OK: true, DeviceTime: &dt, Logs: [][2]string{{"7", dt}}, ClockRead: time.Now().Add(-time.Second)}
	if err := c.ReportAttendance(context.Background(), 5, res); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("muốn 2 lượt (5xx rồi OK), được %d", calls.Load())
	}
	first, second := <-ages, <-ages
	if first < 1000 || second < first+40 {
		t.Fatalf("clock_age_ms phải tăng theo lượt gửi lại: %d rồi %d", first, second)
	}

	notMine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer notMine.Close()
	calls.Store(0)
	c = New(notMine.URL, "tok", "test")
	c.reportWait = time.Millisecond
	if err := c.ReportAttendance(context.Background(), 5, res); err == nil || calls.Load() != 1 {
		t.Fatalf("4xx: muốn lỗi sau đúng 1 lượt, được err=%v sau %d lượt", err, calls.Load())
	}
}
