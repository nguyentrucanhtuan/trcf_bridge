package core

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nguyentrucanhtuan/trcf_bridge/internal/attendance"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/config"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/printer"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/transport"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk/zkfake"
)

// Tiêu chí 10 của phiếu 048 delta bridge-chuyen-tiep: cầu nối đang đọc 50.000 log của một
// máy chấm công (chậm) thì lệnh in tới sau vẫn ra NGAY — tờ bill không chờ lượt đọc xong;
// và việc chấm công lỗi (máy tắt) không làm cầu nối ngừng in.
func TestChamCongKhongChanIn(t *testing.T) {
	// Máy in LAN giả.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, c)
			c.Close()
		}
	}()

	// Máy chấm công giả: 50.000 log, trả lời yêu cầu đọc log sau 3 s (dưới hạn chờ lệnh 5 s của timeout 5).
	const n = 50_000
	logs := make([]zkfake.Log, n)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := range logs {
		logs[i] = zkfake.Log{UserID: "7", Time: start.Add(time.Duration(i) * 50 * time.Second)}
	}
	dev, err := zkfake.Start(zkfake.Config{Logs: logs, ReadDelay: 3 * time.Second, Gap: time.Microsecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dev.Close)
	off, err := zkfake.Start(zkfake.Config{TCP: zkfake.TCPRefuse, UDP: zkfake.UDPSilent})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(off.Close)

	type event struct {
		what string
		at   time.Time
		body attendance.Result
	}
	events := make(chan event, 8)
	var polls atomic.Int32
	var capsMissing atomic.Int32
	bill := []byte("\x1b@HOA DON 7\x1dV\x00")
	var mu sync.Mutex
	queue := []map[string]any{
		{"job_id": 1, "kind": "attendance", "attendance": map[string]any{"op": "test", "host": off.Host(), "port": off.Port(), "timeout": 1, "budget_ms": 3000}},
		{"job_id": 2, "kind": "attendance", "attendance": map[string]any{"op": "read", "host": dev.Host(), "port": dev.Port(), "timeout": 5, "budget_ms": 30000}},
		{"job_id": 3, "kind": "chua_biet", "whatever": true}, // loại việc lạ: bỏ qua, không làm chết vòng
		{"job_id": 42, "printer_id": 7, "format": "escpos", "data": base64.StdEncoding.EncodeToString(bill)},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get(transport.CapsHeader) != transport.Caps {
			capsMissing.Add(1)
		}
		switch r.URL.Path {
		case "/bridge/jobs/next":
			polls.Add(1)
			mu.Lock()
			var job map[string]any
			if len(queue) > 0 {
				job, queue = queue[0], queue[1:]
			}
			mu.Unlock()
			if job != nil {
				// Lệnh in tới khi lượt đọc log đã bắt đầu: chờ một chút trước khi giao.
				if job["job_id"] == 42 {
					time.Sleep(300 * time.Millisecond)
				}
				_ = json.NewEncoder(w).Encode(job)
				return
			}
			select {
			case <-r.Context().Done():
			case <-time.After(200 * time.Millisecond):
			}
			w.WriteHeader(http.StatusNoContent)
		case "/bridge/jobs/42/result":
			events <- event{what: "print", at: time.Now()}
			w.WriteHeader(http.StatusOK)
		case "/bridge/attendance-jobs/1/result", "/bridge/attendance-jobs/2/result":
			var res attendance.Result
			zr, err := gzip.NewReader(r.Body)
			if err != nil || r.Header.Get("Content-Encoding") != "gzip" {
				t.Errorf("kết quả chấm công phải nén gzip: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := json.NewDecoder(zr).Decode(&res); err != nil {
				t.Errorf("giải mã kết quả chấm công: %v", err)
			}
			events <- event{what: r.URL.Path, at: time.Now(), body: res}
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cfgPath := writeConfig(t, &config.Config{
		ServerURL: srv.URL,
		Token:     "tok",
		Printers:  []config.Binding{{PrinterID: 7, Printer: printer.Config{Kind: printer.KindNet, Target: ln.Addr().String()}}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	begin := time.Now()
	go func() { done <- Run(ctx, cfgPath, "test") }()

	got := map[string]event{}
	for len(got) < 3 {
		select {
		case e := <-events:
			got[e.what] = e
		case <-time.After(20 * time.Second):
			t.Fatalf("quá 20 s mới nhận %d/3 kết quả: %v", len(got), got)
		}
	}
	print, read, failed := got["print"], got["/bridge/attendance-jobs/2/result"], got["/bridge/attendance-jobs/1/result"]
	if !print.at.Before(read.at) {
		t.Fatalf("bill ra SAU lượt đọc log (in %v, đọc xong %v) — việc chấm công đang chặn in", print.at.Sub(begin), read.at.Sub(begin))
	}
	if print.at.Sub(begin) > 2500*time.Millisecond {
		t.Fatalf("bill ra sau %v — phải ra ngay, không chờ máy chấm công", print.at.Sub(begin))
	}
	if !read.body.OK || len(read.body.Logs) != n {
		t.Fatalf("lượt đọc: OK=%v, %d log (muốn %d), lỗi %+v", read.body.OK, len(read.body.Logs), n, read.body.Error)
	}
	if read.body.Logs[0] != [2]string{"7", "2026-11-01 00:00:00"} {
		t.Fatalf("log đầu %v", read.body.Logs[0])
	}
	if failed.body.OK || failed.body.Error == nil || zk.Code(zk.DecodeError(failed.body.Error)) == "" {
		t.Fatalf("máy tắt phải trả lỗi mang mã errno: %+v", failed.body)
	}
	if capsMissing.Load() != 0 {
		t.Fatalf("%d request lên ERP thiếu header khả năng chấm công", capsMissing.Load())
	}
	t.Logf("bill ra sau %v · đọc 50.000 log xong sau %v", print.at.Sub(begin).Round(time.Millisecond), read.at.Sub(begin).Round(time.Millisecond))

	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run trả lỗi khi dừng: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("huỷ ctx mà Run không dừng")
	}
}

type fakeReporter struct {
	mu   sync.Mutex
	got  map[int64]attendance.Result
	done chan int64
}

func (f *fakeReporter) ReportAttendance(_ context.Context, id int64, res attendance.Result) error {
	f.mu.Lock()
	f.got[id] = res
	f.mu.Unlock()
	f.done <- id
	return nil
}

// Hết chỗ (đã đủ maxAttendanceJobs việc chạy) thì việc mới chờ — tới hạn mà chưa tới lượt
// thì báo bận, KHÔNG chạy quá trần; việc thiếu nội dung báo lỗi chứ không treo.
func TestChamCongCoTranDongThoi(t *testing.T) {
	slow, err := zkfake.Start(zkfake.Config{ReadDelay: 2 * time.Second, Logs: []zkfake.Log{{UserID: "7", Time: time.Now()}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(slow.Close)
	rep := &fakeReporter{got: map[int64]attendance.Result{}, done: make(chan int64, 16)}
	a := newAttendanceRunner(context.Background(), rep)
	for i := range maxAttendanceJobs + 1 {
		a.dispatch(&transport.Job{ID: int64(i + 1), Kind: transport.KindAttendance,
			Attendance: &attendance.Task{Op: attendance.OpRead, Host: slow.Host(), Port: slow.Port(), Timeout: 2, BudgetMS: 1000}})
	}
	a.dispatch(&transport.Job{ID: 99, Kind: transport.KindAttendance})
	a.wait()
	if len(rep.got) != maxAttendanceJobs+2 {
		t.Fatalf("muốn %d kết quả, được %d", maxAttendanceJobs+2, len(rep.got))
	}
	busy := 0
	for id, res := range rep.got {
		if res.OK {
			t.Fatalf("việc %d không thể OK trong 1 s với máy chậm 2 s", id)
		}
		if res.Error != nil && strings.Contains(res.Error.Message, "đang bận") {
			busy++
		}
	}
	if busy != 1 {
		t.Fatalf("muốn đúng 1 việc báo bận (vượt trần %d), được %d: %+v", maxAttendanceJobs, busy, rep.got)
	}
	if rep.got[99].Error == nil {
		t.Fatal("việc thiếu nội dung phải báo lỗi")
	}
}

// Panic trong lúc làm việc chấm công (gói zk lạ) không giết tiến trình: việc báo hỏng, chỗ được trả lại.
func TestChamCongPanicKhongGietCauNoi(t *testing.T) {
	rep := &fakeReporter{got: map[int64]attendance.Result{}, done: make(chan int64, 16)}
	a := newAttendanceRunner(context.Background(), rep)
	a.exec = func(context.Context, attendance.Task, time.Time) attendance.Result { panic("gói hỏng") }
	for i := range maxAttendanceJobs + 2 { // nhiều hơn trần: chỗ không được trả thì việc cuối báo bận
		a.dispatch(&transport.Job{ID: int64(i + 1), Kind: transport.KindAttendance,
			Attendance: &attendance.Task{Op: attendance.OpTest, Host: "127.0.0.1", Port: 4370, BudgetMS: 5000}})
		<-rep.done
	}
	a.wait()
	for id, res := range rep.got {
		if res.OK || res.Error == nil || !strings.Contains(res.Error.Message, "lỗi lạ") {
			t.Fatalf("việc %d: muốn báo hỏng vì panic, được %+v", id, res.Error)
		}
	}
	if len(a.slots) != 0 {
		t.Fatalf("còn %d chỗ bị giữ sau panic", len(a.slots))
	}
}
